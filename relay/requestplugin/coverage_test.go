package requestplugin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// limitContext is a relay request on path with body, past its ingress stage,
// from group default, on a channel that enforces the client's output limits
// for that group.
func limitContext(t *testing.T, path string, format types.RelayFormat, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("group", "default")
	c.Set("id", 5)
	c.Set("username", "alice")
	c.Set("token_id", 9)
	c.Set("token_name", "ci")
	c.Set(common.RequestIdKey, "req-1")
	_, _, apiErr := Ingress(c, format)
	require.Nil(t, apiErr)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{
		EnforceOutputLimits:       true,
		EnforceOutputLimitGroups: []string{"default"},
	})
	return c, recorder
}

// claudeAnswer is a non-stream Claude answer with text.
func claudeAnswer(text string) string {
	encoded, _ := common.Marshal(gin.H{"content": []gin.H{{"type": "text", "text": text}}, "stop_reason": "end_turn"})
	return string(encoded)
}

// claudeEvent is one event of a Claude stream.
func claudeEvent(name, data string) string {
	return "event: " + name + "\ndata: " + data + "\n\n"
}

// claudeText joins the text of a Claude stream's deltas.
func claudeText(body string) string {
	var text strings.Builder
	for _, data := range sseData(body) {
		if gjson.Get(data, "type").Str == "content_block_delta" {
			text.WriteString(gjson.Get(data, "delta.text").Str)
		}
	}
	return text.String()
}

// geminiAnswer is a non-stream Gemini answer with text.
func geminiAnswer(text string) string {
	encoded, _ := common.Marshal(gin.H{"candidates": []gin.H{{"index": 0,
		"content": gin.H{"role": "model", "parts": []gin.H{{"text": text}}}, "finishReason": "STOP"}}})
	return string(encoded)
}

// geminiChunk is one text chunk of a Gemini stream.
func geminiChunk(text string) string {
	encoded, _ := common.Marshal(gin.H{"candidates": []gin.H{{"index": 0,
		"content": gin.H{"role": "model", "parts": []gin.H{{"text": text}}}}}})
	return "data: " + string(encoded) + "\n\n"
}

// geminiText joins the text of a Gemini stream's parts.
func geminiText(body string) string {
	var text strings.Builder
	for _, data := range sseData(body) {
		for _, part := range gjson.Get(data, "candidates.0.content.parts").Array() {
			text.WriteString(part.Get("text").Str)
		}
	}
	return text.String()
}

// Without the channel toggle the response path stays as it is, even for a
// request that asks for limits.
func TestOutputLimitOffLeavesTheAnswerAlone(t *testing.T) {
	c, recorder := replyContext(t, "/v1/chat/completions", types.RelayFormatOpenAI)
	writer := c.Writer
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	assert.True(t, c.Writer == writer)
	writeAnswer(c, chatAnswer("before END and after"))
	finish()
	assert.Equal(t, chatAnswer("before END and after"), recorder.Body.String())
}

// The enforcement is scoped: a request from a group the channel does not
// list, or a channel that lists none, keeps the plain response path.
func TestOutputLimitScopesToTheListedGroups(t *testing.T) {
	t.Run("group not listed", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","stop":["END"]}`)
		common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{
			EnforceOutputLimits:       true,
			EnforceOutputLimitGroups: []string{"other"},
		})
		writer := c.Writer
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatOpenAI, info)
		assert.True(t, c.Writer == writer)
		writeAnswer(c, chatAnswer("before END and after"))
		finish()
		assert.Equal(t, chatAnswer("before END and after"), recorder.Body.String())
	})

	t.Run("no group listed", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","stop":["END"]}`)
		common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{EnforceOutputLimits: true})
		writer := c.Writer
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatOpenAI, info)
		assert.True(t, c.Writer == writer)
		writeAnswer(c, chatAnswer("before END and after"))
		finish()
		assert.Equal(t, chatAnswer("before END and after"), recorder.Body.String())
	})
}

// The limiter runs without a plan: no request plugin instance is needed.
func TestOutputLimitCutsNonStreamAnswersAtStopSequence(t *testing.T) {
	c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","stop":["END"]}`)
	require.Nil(t, planOf(c))
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	writeAnswer(c, chatAnswer("before END and after"))
	finish()

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Equal(t, "before ", gjson.Get(recorder.Body.String(), "choices.0.message.content").Str)
	assert.Equal(t, "stop", gjson.Get(recorder.Body.String(), "choices.0.finish_reason").Str)
	assert.NotContains(t, recorder.Body.String(), "after")
	assert.Empty(t, info.RequestPluginSteps)
	assert.Empty(t, info.RequestPluginRecord)
}

func TestOutputLimitCutsNonStreamAnswersAtTokenLimit(t *testing.T) {
	// Chat Completions falls back to max_tokens.
	c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","max_tokens":5}`)
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	answer := "one two three four five six seven eight nine ten"
	writeAnswer(c, chatAnswer(answer))
	finish()

	body := recorder.Body.String()
	assert.Equal(t, http.StatusOK, recorder.Code)
	got := gjson.Get(body, "choices.0.message.content").Str
	assert.True(t, strings.HasPrefix(answer, got), "cut text %q is not a prefix of the answer", got)
	assert.NotContains(t, got, "six")
	assert.Equal(t, "length", gjson.Get(body, "choices.0.finish_reason").Str)
}

// A stream the limiter cuts ends cleanly: the text before the cut goes out,
// then the finish of the limit that hit, and what the handler writes after is
// dropped.
func TestOutputLimitCutsStreamsAtStopSequence(t *testing.T) {
	c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","stop":["END"]}`)
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

	write(chatChunk("before ", ""))
	write(chatChunk("END and after", ""))
	finish()

	body := recorder.Body.String()
	assert.Equal(t, "before ", chatText(body))
	assert.NotContains(t, body, "after")
	data := sseData(body)
	require.GreaterOrEqual(t, len(data), 2)
	assert.Equal(t, "stop", gjson.Get(data[len(data)-2], "choices.0.finish_reason").Str)
	assert.Equal(t, "chatcmpl-1", gjson.Get(data[len(data)-2], "id").Str)
	assert.Empty(t, gjson.Get(data[len(data)-2], "choices.0.delta.content").Str)
	assert.Equal(t, "[DONE]", data[len(data)-1])
	// The handler's later writes are dropped.
	write(chatChunk(" more", ""))
	assert.Equal(t, "before ", chatText(recorder.Body.String()))
}

// A stop sequence split across two chunks is still found whole: the text of
// the first is held back far enough to meet it.
func TestOutputLimitFindsStopSequencesAcrossChunks(t *testing.T) {
	c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","stop":["END"]}`)
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

	write(chatChunk("hello EN", ""))
	write(chatChunk("D world", ""))
	finish()

	body := recorder.Body.String()
	assert.Equal(t, "hello ", chatText(body))
	assert.NotContains(t, body, "world")
	assert.Equal(t, "[DONE]", sseData(body)[len(sseData(body))-1])
}

func TestOutputLimitCutsStreamsAtTokenLimit(t *testing.T) {
	c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt","max_completion_tokens":5}`)
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

	answer := "one two three four five six seven eight nine ten"
	write(chatChunk(answer, ""))
	write(chatChunk("", "stop"))
	write("data: [DONE]\n\n")
	finish()

	body := recorder.Body.String()
	got := chatText(body)
	assert.True(t, strings.HasPrefix(answer, got), "cut text %q is not a prefix of the answer", got)
	assert.NotContains(t, got, "six")
	data := sseData(body)
	assert.Equal(t, "length", gjson.Get(data[len(data)-2], "choices.0.finish_reason").Str)
	assert.Equal(t, "[DONE]", data[len(data)-1])
}

// A request that asks for neither limit leaves the answer as it is.
func TestOutputLimitWithoutLimitsLeavesTheAnswerAlone(t *testing.T) {
	c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt"}`)
	writer := c.Writer
	info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	assert.True(t, c.Writer == writer)
	writeAnswer(c, chatAnswer("a plain answer"))
	finish()
	assert.Equal(t, chatAnswer("a plain answer"), recorder.Body.String())
}

func TestOutputLimitCutsClaudeAnswers(t *testing.T) {
	t.Run("non-stream", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/messages", types.RelayFormatClaude, `{"model":"claude","stop_sequences":["END"],"max_tokens":100}`)
		info := replyInfo(types.RelayFormatClaude, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatClaude, info)
		writeAnswer(c, claudeAnswer("before END and after"))
		finish()

		body := recorder.Body.String()
		assert.Equal(t, http.StatusOK, recorder.Code)
		assert.Equal(t, "before ", gjson.Get(body, "content.0.text").Str)
		assert.Equal(t, "stop_sequence", gjson.Get(body, "stop_reason").Str)
		assert.Equal(t, "END", gjson.Get(body, "stop_sequence").Str)
		assert.NotContains(t, body, "after")
	})

	t.Run("stream", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/messages", types.RelayFormatClaude, `{"model":"claude","stop_sequences":["END"],"max_tokens":100}`)
		info := replyInfo(types.RelayFormatClaude, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatClaude, info)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

		write(claudeEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
		write(claudeEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"before "}}`))
		write(claudeEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"END and after"}}`))
		finish()

		body := recorder.Body.String()
		assert.Equal(t, "before ", claudeText(body))
		assert.NotContains(t, body, "after")
		assert.Contains(t, body, "event: content_block_stop\n")
		assert.Contains(t, body, `"stop_reason":"stop_sequence"`)
		assert.Contains(t, body, `"stop_sequence":"END"`)
		assert.True(t, strings.HasSuffix(body, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	})
}

func TestOutputLimitCutsGeminiAnswers(t *testing.T) {
	t.Run("non-stream", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1beta/models/gemini:generateContent", types.RelayFormatGemini, `{"generationConfig":{"stopSequences":["END"]}}`)
		info := replyInfo(types.RelayFormatGemini, relayconstant.RelayModeGemini)
		finish := Reply(c, types.RelayFormatGemini, info)
		writeAnswer(c, geminiAnswer("before END and after"))
		finish()

		body := recorder.Body.String()
		assert.Equal(t, http.StatusOK, recorder.Code)
		assert.Equal(t, "before ", gjson.Get(body, "candidates.0.content.parts.0.text").Str)
		assert.NotContains(t, body, "after")
	})

	t.Run("stream", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1beta/models/gemini:streamGenerateContent", types.RelayFormatGemini, `{"generationConfig":{"stopSequences":["END"]}}`)
		info := replyInfo(types.RelayFormatGemini, relayconstant.RelayModeGemini)
		finish := Reply(c, types.RelayFormatGemini, info)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

		write(geminiChunk("before "))
		write(geminiChunk("END and after"))
		finish()

		body := recorder.Body.String()
		assert.Equal(t, "before ", geminiText(body))
		assert.NotContains(t, body, "after")
		assert.Contains(t, body, `"finishReason":"STOP"`)
	})
}
