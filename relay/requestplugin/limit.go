package requestplugin

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

// Parts of the output limiter. The limiter is a native target of the reply
// checks, ahead of the instances: it enforces the client's stop sequences and
// completion token limit on channels whose upstreams drop them
// (ChannelSettings.EnforceOutputLimits, scoped by
// ChannelSettings.EnforceOutputLimitGroups), cutting the answer where the
// request ends it and ending it cleanly with the matching finish reason.
// Usage and billing stay as the upstream reported them.
const (
	// limitHoldUnits is the most UTF-16 code units held back between calls
	// while a stop sequence may still arrive split across two of them.
	limitHoldUnits = 8192
	// limitTokenTail is the UTF-16 code units of each output recounted on
	// every call; the text before them is counted once. BPE pieces cross
	// that boundary, so the count stays exact to within a couple of tokens.
	limitTokenTail = 64
)

// replyTruncation is the clean cut of an answer the limiter made: the stream
// ends after the released text instead of an error, with the finish reason of
// the limit that hit.
type replyTruncation struct {
	// reason is why the answer ended: replyLimitStop or replyLimitLength.
	reason string
	// sequence is the stop sequence that ended the answer.
	sequence string
}

// Reasons a truncated answer ended.
const (
	replyLimitStop   = "stop"
	replyLimitLength = "length"
)

// describe is the limit that ended the answer, for the log.
func (t *replyTruncation) describe() string {
	if t.reason == replyLimitStop {
		return "stop sequence"
	}
	return "completion token limit"
}

// limitSeen is one output's whole text and the token count of its frozen
// prefix.
type limitSeen struct {
	text  string
	units int
	// frozenUnits and frozenTokens count the text before the last
	// limitTokenTail units once; the tail after them is recounted per call.
	frozenUnits  int
	frozenTokens int
}

// limitEnforcer reads an answer's text before the reply hook instances and
// cuts it where the client's own request ends it: at a stop sequence, or at
// the completion token limit. The rest of the answer is dropped and the
// upstream request canceled.
type limitEnforcer struct {
	sequences []string
	maxTokens int
	// hold is one less than the longest stop sequence, in UTF-16 code units:
	// that much text stays back between calls so a sequence split across
	// their boundary is still found whole.
	hold  int
	model string
	seen  map[int]*limitSeen
}

// limitCut is the limiter's cut of one call: the text each output of it still
// passes on, and how the answer ends.
type limitCut struct {
	released map[int]string
	reason   string
	sequence string
}

// newLimitEnforcer reads the client's stop sequences and completion token
// limit from the request body, in the client's format. It returns nil when
// the request asks for neither.
func newLimitEnforcer(c *gin.Context, format types.RelayFormat, info *relaycommon.RelayInfo) *limitEnforcer {
	var paths []string
	switch format {
	case types.RelayFormatOpenAI:
		paths = []string{"stop", "max_completion_tokens", "max_tokens"}
	case types.RelayFormatClaude:
		paths = []string{"stop_sequences", "max_tokens"}
	case types.RelayFormatGemini:
		paths = []string{"generationConfig.stopSequences", "generationConfig.maxOutputTokens"}
	default:
		return nil
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil
	}
	values, err := common.ReadBodyJSONFields(storage, paths...)
	if err != nil {
		return nil
	}
	limiter := &limitEnforcer{model: info.OriginModelName, seen: map[int]*limitSeen{}}
	limits := func(completion, tokens ojson.Result) {
		limiter.readStop(completion)
		if tokens.Type == ojson.Number && tokens.Int() > 0 {
			limiter.maxTokens = int(tokens.Int())
		}
	}
	if format == types.RelayFormatOpenAI {
		// Chat Completions falls back to max_tokens.
		limit := values[1]
		if limit.Type != ojson.Number {
			limit = values[2]
		}
		limits(values[0], limit)
	} else {
		limits(values[0], values[1])
	}
	if len(limiter.sequences) == 0 && limiter.maxTokens <= 0 {
		return nil
	}
	limiter.hold = max(0, limitSequenceUnits(limiter.sequences)-1)
	return limiter
}

// readStop collects the stop sequences of a request: a single string or an
// array of them. Sequences too long to hold back are dropped.
func (l *limitEnforcer) readStop(value ojson.Result) {
	var sequences []string
	switch {
	case value.Type == ojson.String:
		sequences = []string{value.Str}
	case value.IsArray():
		for _, member := range value.Array() {
			if member.Type == ojson.String {
				sequences = append(sequences, member.Str)
			}
		}
	}
	l.sequences = make([]string, 0, len(sequences))
	for _, sequence := range sequences {
		if sequence != "" && jsplugin.UTF16Len(sequence) <= limitHoldUnits+1 {
			l.sequences = append(l.sequences, sequence)
		}
	}
}

// limitSequenceUnits is the longest stop sequence, in UTF-16 code units.
func limitSequenceUnits(sequences []string) int {
	longest := 0
	for _, sequence := range sequences {
		longest = max(longest, jsplugin.UTF16Len(sequence))
	}
	return longest
}

// check reads the unread text of one call's outputs and reports the cut, nil
// when no limit hit. The text before a stop sequence and within the token
// limit passes on; the rest of the answer ends.
func (l *limitEnforcer) check(outputs []jsplugin.ReplyOutput) *limitCut {
	var cut *limitCut
	for _, output := range outputs {
		seen := l.seen[output.Index]
		if seen == nil {
			seen = &limitSeen{}
			l.seen[output.Index] = seen
		}
		// The input is what the limiter held back plus new text; the new
		// part starts where the seen text ends.
		from := max(0, seen.units-output.Offset)
		seen.text += output.Text[utf16Byte(output.Text, from, false):]
		seen.units = output.Offset + jsplugin.UTF16Len(output.Text)
		end, reason, sequence := l.limit(output, seen)
		if end < 0 {
			continue
		}
		if cut == nil {
			cut = &limitCut{released: map[int]string{}, reason: reason, sequence: sequence}
		}
		cut.released[output.Index] = output.Text[:end]
	}
	if cut == nil {
		return nil
	}
	// The outputs this cut did not touch pass on what they hold.
	for _, output := range outputs {
		if _, kept := cut.released[output.Index]; !kept {
			cut.released[output.Index] = output.Text
		}
	}
	return cut
}

// limit reports where an output's answer ends: the byte offset in its input
// where the earliest stop sequence begins, or the longest prefix whose token
// count stays within the limit. It returns -1 when neither hit. The earliest
// of the two wins.
func (l *limitEnforcer) limit(output jsplugin.ReplyOutput, seen *limitSeen) (int, string, string) {
	end, sequence := -1, ""
	for _, candidate := range l.sequences {
		if at := strings.Index(output.Text, candidate); at >= 0 && (end < 0 || at < end) {
			end, sequence = at, candidate
		}
	}
	if l.maxTokens > 0 && seen.tokens(l.model) > l.maxTokens {
		// The count is of the whole text, so the prefix stays within it only
		// down to what the limiter already released.
		units := l.cutUnits(seen)
		if at := utf16Byte(output.Text, max(0, units-output.Offset), false); end < 0 || at < end {
			end, sequence = at, ""
		}
	}
	if end < 0 {
		return -1, "", ""
	}
	if sequence != "" {
		return end, replyLimitStop, sequence
	}
	return end, replyLimitLength, ""
}

// cutUnits returns the UTF-16 length of the longest prefix of the output's
// text whose token count stays within the limit, searching by bisection. The
// token count of a prefix is not strictly monotonic — BPE pieces merge — so
// the search may stop a token short or late of the exact boundary; the
// limiter is a cutoff, not an exact token budget.
func (l *limitEnforcer) cutUnits(seen *limitSeen) int {
	units := seen.units
	lo, hi := 0, units
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if l.countUnits(seen.text, mid) <= l.maxTokens {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// countUnits counts the tokens of the first units UTF-16 code units of text.
func (l *limitEnforcer) countUnits(text string, units int) int {
	return tokenkit.Count(l.model, text[:utf16Byte(text, units, false)])
}

// tokens counts the whole text of the output: its frozen prefix once, its
// tail on every call.
func (s *limitSeen) tokens(model string) int {
	if freeze := max(0, s.units-limitTokenTail); freeze > s.frozenUnits {
		s.frozenTokens += tokenkit.Count(model, s.text[utf16Byte(s.text, s.frozenUnits, false):utf16Byte(s.text, freeze, false)])
		s.frozenUnits = freeze
	}
	return s.frozenTokens + tokenkit.Count(model, s.text[utf16Byte(s.text, s.frozenUnits, false):])
}
