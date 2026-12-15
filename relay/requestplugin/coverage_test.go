package requestplugin

import (
	"fmt"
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
		EnforceOutputLimits:      true,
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
			EnforceOutputLimits:      true,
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

// sub2apiChunk is one Chat Completions SSE chunk shaped as sub2api's
// Responses→Chat Completions converter emits it for a ChatGPT subscription
// upstream: one choice whose delta carries the role, the content, the
// reasoning or the tool calls (content and reasoning_content are pointers, so
// the finish chunk carries an empty content string). The choice object is
// verbatim; sub2apiChunkFinish and sub2apiUsageChunk cover the terminal
// chunks.
func sub2apiChunk(choice string) string {
	return fmt.Sprintf("data: {\"id\":\"chatcmpl-sub2api\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-6.2-astra\",\"choices\":[%s]}\n\n", choice)
}

// sub2apiFinish is sub2api's finish chunk: an empty content string and the
// reason the answer ended.
func sub2apiFinish(reason string) string {
	return sub2apiChunk(fmt.Sprintf(`{"index":0,"delta":{"content":""},"finish_reason":%q}`, reason))
}

// sub2apiUsage is sub2api's usage chunk: an empty choices array, so no output
// of the answer carries it, and the usage of the whole answer.
const sub2apiUsage = "data: {\"id\":\"chatcmpl-sub2api\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-6.2-astra\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":9,\"total_tokens\":19}}\n\n"

// The stream shapes a real ChatGPT subscription upstream produces through
// sub2api: a role chunk, reasoning deltas, content deltas, tool-call deltas,
// a finish chunk whose delta.content is an empty string, and a usage chunk
// with an empty choices array. The limiter reads the content text only, cuts
// it where the request ends it, and the stream still ends cleanly with the
// id of the chunks it saw.
func TestOutputLimitCutsSub2apiShapedStreams(t *testing.T) {
	t.Run("stop sequence", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt-6.2-astra","stop":["END"]}`)
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatOpenAI, info)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

		write(sub2apiChunk(`{"index":0,"delta":{"role":"assistant"}}`))
		write(sub2apiChunk(`{"index":0,"delta":{"reasoning_content":"the user wants a story "}}`))
		write(sub2apiChunk(`{"index":0,"delta":{"reasoning_content":"about the sea"}}`))
		write(sub2apiChunk(`{"index":0,"delta":{"content":"before "}}`))
		write(sub2apiChunk(`{"index":0,"delta":{"content":"EN"}}`))
		// The marker split across two chunks is still found whole.
		write(sub2apiChunk(`{"index":0,"delta":{"content":"D and after"}}`))
		// sub2api's terminal chunks never reach the client: the answer ended.
		write(sub2apiFinish("stop"))
		write(sub2apiUsage)
		write("data: [DONE]\n\n")
		finish()

		body := recorder.Body.String()
		data := sseData(body)
		require.Len(t, data, 8)
		// The role and reasoning deltas the limiter does not read pass through
		// as they are, ahead of the content.
		assert.Contains(t, data[0], `"role":"assistant"`)
		assert.Contains(t, body, `"reasoning_content":"the user wants a story "`)
		assert.Contains(t, body, `"reasoning_content":"about the sea"`)
		assert.Equal(t, "before ", chatText(body))
		assert.NotContains(t, body, "after")
		assert.NotContains(t, body, "usage")
		// The answer ends with the limiter's finish and the DONE sentinel.
		assert.Equal(t, "stop", gjson.Get(data[len(data)-2], "choices.0.finish_reason").Str)
		assert.Equal(t, "chatcmpl-sub2api", gjson.Get(data[len(data)-2], "id").Str)
		assert.Empty(t, gjson.Get(data[len(data)-2], "choices.0.delta.content").Str)
		assert.Equal(t, "[DONE]", data[len(data)-1])
		// The handler's later writes are dropped.
		write(sub2apiChunk(`{"index":0,"delta":{"content":" more"}}`))
		assert.Len(t, recorder.Body.String(), len(body))
	})

	t.Run("token limit during a tool call answer", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt-6.2-astra","max_completion_tokens":5}`)
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatOpenAI, info)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

		answer := "one two three four five six seven eight nine ten"
		write(sub2apiChunk(`{"index":0,"delta":{"role":"assistant"}}`))
		write(sub2apiChunk(`{"index":0,"delta":{"reasoning_content":"the tool needs a city"}}`))
		write(sub2apiChunk(fmt.Sprintf(`{"index":0,"delta":{"content":%q}}`, answer)))
		write(sub2apiChunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather"}}]}}`))
		write(sub2apiChunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"Paris\"}"}}]}}`))
		write(sub2apiFinish("tool_calls"))
		write(sub2apiUsage)
		write("data: [DONE]\n\n")
		finish()

		body := recorder.Body.String()
		data := sseData(body)
		require.Len(t, data, 5)
		got := chatText(body)
		assert.True(t, strings.HasPrefix(answer, got), "cut text %q is not a prefix of the answer", got)
		assert.NotContains(t, got, "six")
		// A cut answer carries no partial tool call: the deltas after the cut
		// never reach the client, and neither does the terminal usage.
		assert.NotContains(t, body, "tool_calls")
		assert.NotContains(t, body, "get_weather")
		assert.NotContains(t, body, "usage")
		assert.Equal(t, "length", gjson.Get(data[len(data)-2], "choices.0.finish_reason").Str)
		assert.Equal(t, "chatcmpl-sub2api", gjson.Get(data[len(data)-2], "id").Str)
		assert.Equal(t, "[DONE]", data[len(data)-1])
	})

	t.Run("no limit hit passes the whole answer through", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt-6.2-astra","stop":["NEVER"]}`)
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatOpenAI, info)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		write := func(text string) { _, _ = c.Writer.Write([]byte(text)) }

		chunks := []string{
			sub2apiChunk(`{"index":0,"delta":{"role":"assistant"}}`),
			sub2apiChunk(`{"index":0,"delta":{"reasoning_content":"the weather tool needs a city"}}`),
			sub2apiChunk(`{"index":0,"delta":{"content":"before the tool runs"}}`),
			sub2apiChunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather"}}]}}`),
			sub2apiChunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"Paris\"}"}}]}}`),
			sub2apiFinish("tool_calls"),
			sub2apiUsage,
			"data: [DONE]\n\n",
		}
		for _, chunk := range chunks {
			write(chunk)
		}
		finish()

		body := recorder.Body.String()
		data := sseData(body)
		// The content chunk splits where the limiter holds text back for a
		// stop sequence that may still arrive: the tail goes out in a chunk
		// of its own ahead of the next event, so the client still gets the
		// whole text in order.
		require.Len(t, data, 9)
		assert.Equal(t, "before the tool runs", chatText(body))
		assert.Equal(t, "chatcmpl-sub2api", gjson.Get(data[3], "id").Str)
		// The chunks the limiter does not read pass as sub2api wrote them,
		// upstream finish reason and terminal usage included.
		for _, chunk := range append(chunks[:2], chunks[3:]...) {
			assert.Contains(t, body, chunk)
		}
		assert.Equal(t, "[DONE]", data[len(data)-1])
	})

	t.Run("non-stream with reasoning_content", func(t *testing.T) {
		c, recorder := limitContext(t, "/v1/chat/completions", types.RelayFormatOpenAI, `{"model":"gpt-6.2-astra","stop":["END"]}`)
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		finish := Reply(c, types.RelayFormatOpenAI, info)
		writeAnswer(c, `{"id":"chatcmpl-sub2api","object":"chat.completion","created":1700000000,"model":"gpt-6.2-astra","choices":[{"index":0,"message":{"role":"assistant","reasoning_content":"thinking about the story","content":"before END and after"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
		finish()

		body := recorder.Body.String()
		assert.Equal(t, http.StatusOK, recorder.Code)
		assert.Equal(t, "before ", gjson.Get(body, "choices.0.message.content").Str)
		// The reasoning the limiter does not read stays as the upstream wrote
		// it, and so does the usage.
		assert.Equal(t, "thinking about the story", gjson.Get(body, "choices.0.message.reasoning_content").Str)
		assert.EqualValues(t, 30, gjson.Get(body, "usage.total_tokens").Int())
		assert.Equal(t, "stop", gjson.Get(body, "choices.0.finish_reason").Str)
		assert.NotContains(t, body, "after")
	})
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
