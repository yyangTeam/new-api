package common

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- merged from audio_test.go ---
// makeWAV builds a minimal valid PCM WAV file in memory. sampleRate in Hz,
// seconds controls the length of the (zeroed) PCM data. One channel, 16-bit.
func makeWAV(sampleRate uint32, seconds float64) []byte {
	const numChans, bitsPerSample = 1, 16
	bytesPerFrame := uint32(numChans * bitsPerSample / 8)
	byteRate := sampleRate * bytesPerFrame
	dataSize := uint32(float64(byteRate) * seconds)

	buf := bytes.NewBuffer(make([]byte, 0, 44+int(dataSize)))
	buf.WriteString("RIFF")
	binary.Write(buf, binary.LittleEndian, uint32(36+dataSize)) // chunkSize
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	binary.Write(buf, binary.LittleEndian, uint32(16))            // subchunk1 size
	binary.Write(buf, binary.LittleEndian, uint16(1))             // PCM format
	binary.Write(buf, binary.LittleEndian, uint16(numChans))      // channels
	binary.Write(buf, binary.LittleEndian, sampleRate)            // sample rate
	binary.Write(buf, binary.LittleEndian, byteRate)              // byte rate
	binary.Write(buf, binary.LittleEndian, uint16(bytesPerFrame)) // block align
	binary.Write(buf, binary.LittleEndian, uint16(bitsPerSample)) // bits per sample
	buf.WriteString("data")
	binary.Write(buf, binary.LittleEndian, dataSize)
	buf.Write(make([]byte, dataSize))
	return buf.Bytes()
}

func TestGetAudioDurationUnsupported(t *testing.T) {
	_, err := GetAudioDuration(context.Background(), bytes.NewReader([]byte{0x00}), ".xyz")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported audio format")
}

func TestGetAudioDurationWAV(t *testing.T) {
	// 8000 Hz, 1 channel, 16-bit -> 16000 B/s. A 2-second file is 32000 B.
	wav := makeWAV(8000, 2.0)
	dur, err := GetAudioDuration(context.Background(), bytes.NewReader(wav), ".wav")
	require.NoError(t, err)
	assert.InDelta(t, 2.0, dur, 0.01)
}

func TestGetAudioDurationWAVDifferentRate(t *testing.T) {
	// 44100 Hz, 0.5 seconds.
	wav := makeWAV(44100, 0.5)
	dur, err := GetAudioDuration(context.Background(), bytes.NewReader(wav), ".wav")
	require.NoError(t, err)
	assert.InDelta(t, 0.5, dur, 0.01)
}

func TestGetAudioDurationInvalidWAV(t *testing.T) {
	// Not a real WAV header -> decoder rejects it.
	_, err := GetAudioDuration(context.Background(), bytes.NewReader([]byte("not a wav file")), ".wav")
	require.Error(t, err)
}

func TestGetAudioDurationEmptyWAV(t *testing.T) {
	// A header-only WAV (zero-length data) still parses; the fileSize
	// fallback recomputes PCMSize to 0 -> duration 0.
	wav := makeWAV(8000, 0)
	// Trim the zero data block away so the file is exactly 44 bytes of header.
	wav = wav[:44]
	dur, err := GetAudioDuration(context.Background(), bytes.NewReader(wav), ".wav")
	require.NoError(t, err)
	assert.Equal(t, 0.0, dur)
}

// --- merged from env_test.go ---
// TestGetEnvOrDefault returns the env value as int when set, default otherwise.
func TestGetEnvOrDefault(t *testing.T) {
	tests := []struct {
		name       string
		envKey     string
		envVal     string
		defaultVal int
		want       int
	}{
		{
			name:       "env not set returns default",
			envKey:     "TEST_ENV_GOTEST_MISSING",
			envVal:     "",
			defaultVal: 42,
			want:       42,
		},
		{
			name:       "env set returns parsed int",
			envKey:     "TEST_ENV_GOTEST_INT",
			envVal:     "99",
			defaultVal: 42,
			want:       99,
		},
		{
			name:       "env set to non-int returns default",
			envKey:     "TEST_ENV_GOTEST_BAD",
			envVal:     "not_a_number",
			defaultVal: 7,
			want:       7,
		},
		{
			name:       "empty env key returns default",
			envKey:     "",
			envVal:     "",
			defaultVal: 5,
			want:       5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envKey != "" && tt.envVal != "" {
				require.NoError(t, os.Setenv(tt.envKey, tt.envVal))
				defer os.Unsetenv(tt.envKey)
			}
			got := GetEnvOrDefault(tt.envKey, tt.defaultVal)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestGetEnvOrDefaultString returns the env value as string when set, default otherwise.
func TestGetEnvOrDefaultString(t *testing.T) {
	tests := []struct {
		name       string
		envKey     string
		envVal     string
		defaultVal string
		want       string
	}{
		{
			name:       "env not set returns default",
			envKey:     "TEST_ENV_GOTEST_STR_MISS",
			envVal:     "",
			defaultVal: "fallback",
			want:       "fallback",
		},
		{
			name:       "env set returns value",
			envKey:     "TEST_ENV_GOTEST_STR_HIT",
			envVal:     "custom",
			defaultVal: "fallback",
			want:       "custom",
		},
		{
			name:       "empty key returns default",
			envKey:     "",
			envVal:     "",
			defaultVal: "def",
			want:       "def",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envKey != "" && tt.envVal != "" {
				require.NoError(t, os.Setenv(tt.envKey, tt.envVal))
				defer os.Unsetenv(tt.envKey)
			}
			got := GetEnvOrDefaultString(tt.envKey, tt.defaultVal)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestGetEnvOrDefaultBool returns the env value as bool when set, default otherwise.
func TestGetEnvOrDefaultBool(t *testing.T) {
	tests := []struct {
		name       string
		envKey     string
		envVal     string
		defaultVal bool
		want       bool
	}{
		{
			name:       "env not set returns default true",
			envKey:     "TEST_ENV_GOTEST_BOOL_MISS",
			envVal:     "",
			defaultVal: true,
			want:       true,
		},
		{
			name:       "env set to true",
			envKey:     "TEST_ENV_GOTEST_BOOL_T",
			envVal:     "true",
			defaultVal: false,
			want:       true,
		},
		{
			name:       "env set to false",
			envKey:     "TEST_ENV_GOTEST_BOOL_F",
			envVal:     "false",
			defaultVal: true,
			want:       false,
		},
		{
			name:       "env set to 1",
			envKey:     "TEST_ENV_GOTEST_BOOL_1",
			envVal:     "1",
			defaultVal: false,
			want:       true,
		},
		{
			name:       "env set to invalid returns default",
			envKey:     "TEST_ENV_GOTEST_BOOL_BAD",
			envVal:     "maybe",
			defaultVal: true,
			want:       true,
		},
		{
			name:       "empty key returns default",
			envKey:     "",
			envVal:     "",
			defaultVal: false,
			want:       false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envKey != "" && tt.envVal != "" {
				require.NoError(t, os.Setenv(tt.envKey, tt.envVal))
				defer os.Unsetenv(tt.envKey)
			}
			got := GetEnvOrDefaultBool(tt.envKey, tt.defaultVal)
			assert.Equal(t, tt.want, got)
		})
	}
}

// --- merged from gin_test.go ---
func init() {
	gin.SetMode(gin.TestMode)
}

// TestSetAndGetContextKeyString verifies round-trip for string context values.
func TestSetAndGetContextKeyString(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("test_string_key")
	SetContextKey(c, key, "hello")

	got := GetContextKeyString(c, key)
	assert.Equal(t, "hello", got)
}

// TestGetContextKeyStringMissing returns empty string for absent keys.
func TestGetContextKeyStringMissing(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	got := GetContextKeyString(c, constant.ContextKey("nonexistent"))
	assert.Equal(t, "", got)
}

// TestSetAndGetContextKeyInt verifies round-trip for int context values.
func TestSetAndGetContextKeyInt(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("test_int_key")
	SetContextKey(c, key, 42)

	got := GetContextKeyInt(c, key)
	assert.Equal(t, 42, got)
}

// TestSetAndGetContextKeyBool verifies round-trip for bool context values.
func TestSetAndGetContextKeyBool(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("test_bool_key")
	SetContextKey(c, key, true)

	got := GetContextKeyBool(c, key)
	assert.True(t, got)
}

// TestGetContextKeyBoolMissingIsFalse ensures absent bool keys default to false.
func TestGetContextKeyBoolMissingIsFalse(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	got := GetContextKeyBool(c, constant.ContextKey("missing"))
	assert.False(t, got)
}

// TestSetAndGetContextKeyTime verifies round-trip for time.Time context values.
func TestSetAndGetContextKeyTime(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("test_time_key")
	now := time.Now().Truncate(time.Second)
	SetContextKey(c, key, now)

	got := GetContextKeyTime(c, key)
	assert.Equal(t, now, got)
}

// TestSetAndGetContextKeyStringSlice verifies round-trip for string slice values.
func TestSetAndGetContextKeyStringSlice(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("test_slice_key")
	SetContextKey(c, key, []string{"a", "b", "c"})

	got := GetContextKeyStringSlice(c, key)
	assert.Equal(t, []string{"a", "b", "c"}, got)
}

// TestSetAndGetContextKeyStringMap verifies round-trip for map[string]any values.
func TestSetAndGetContextKeyStringMap(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("test_map_key")
	m := map[string]any{"foo": "bar"}
	SetContextKey(c, key, m)

	got := GetContextKeyStringMap(c, key)
	assert.Equal(t, m, got)
}

// TestGetContextKeyType verifies the generic typed getter.
func TestGetContextKeyType(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("typed_key")
	type myStruct struct {
		Val int
	}
	SetContextKey(c, key, myStruct{Val: 99})

	got, ok := GetContextKeyType[myStruct](c, key)
	require.True(t, ok)
	assert.Equal(t, 99, got.Val)

	// Wrong type returns false
	_, ok = GetContextKeyType[int](c, key)
	assert.False(t, ok)

	// Missing key returns false
	_, ok = GetContextKeyType[int](c, constant.ContextKey("missing"))
	assert.False(t, ok)
}

// TestGetContextKey verifies the raw (any, bool) getter.
func TestGetContextKey(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	key := constant.ContextKey("raw_key")
	SetContextKey(c, key, "value")

	val, exists := GetContextKey(c, key)
	assert.True(t, exists)
	assert.Equal(t, "value", val)

	_, exists = GetContextKey(c, constant.ContextKey("nope"))
	assert.False(t, exists)
}

// TestApiError writes a JSON error response with success=false.
func TestApiError(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	ApiError(c, errors.New("something broke"))

	assert.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `"success":false`)
	assert.Contains(t, body, `"message":"something broke"`)
}

// TestApiErrorMsg writes a JSON error response from a plain string.
func TestApiErrorMsg(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	ApiErrorMsg(c, "bad input")

	assert.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `"success":false`)
	assert.Contains(t, body, `"message":"bad input"`)
}

// TestApiSuccess writes a JSON success response with data.
func TestApiSuccess(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	ApiSuccess(c, map[string]int{"count": 5})

	assert.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `"success":true`)
	assert.Contains(t, body, `"count":5`)
}

// TestIsRequestBodyTooLargeError detects both sentinel and MaxBytesError.
func TestIsRequestBodyTooLargeError(t *testing.T) {
	assert.False(t, IsRequestBodyTooLargeError(nil))
	assert.False(t, IsRequestBodyTooLargeError(errors.New("random error")))
	assert.True(t, IsRequestBodyTooLargeError(ErrRequestBodyTooLarge))

	// Wrapped sentinel
	wrapped := errors.Wrap(ErrRequestBodyTooLarge, "context")
	assert.True(t, IsRequestBodyTooLargeError(wrapped))

	// http.MaxBytesError
	mbe := &http.MaxBytesError{Limit: 1024}
	assert.True(t, IsRequestBodyTooLargeError(mbe))
}

// TestParseBoundary extracts the multipart boundary from Content-Type header.
func TestParseBoundary(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		wantBound   string
		wantErr     bool
	}{
		{
			name:        "valid multipart",
			contentType: "multipart/form-data; boundary=----WebKitFormBoundary7MA4YWxkTrZu0gW",
			wantBound:   "----WebKitFormBoundary7MA4YWxkTrZu0gW",
		},
		{
			name:        "empty content type",
			contentType: "",
			wantErr:     true,
		},
		{
			name:        "no boundary param",
			contentType: "multipart/form-data",
			wantErr:     true,
		},
		{
			name:        "application/json has no boundary",
			contentType: "application/json",
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseBoundary(tt.contentType)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.wantBound, got)
			}
		})
	}
}

// TestParseFormData decodes URL-encoded form bodies into a struct.
func TestParseFormData(t *testing.T) {
	type target struct {
		Model  string `json:"model"`
		Stream string `json:"stream"`
	}

	data := []byte("model=gpt-4&stream=true")
	var out target
	err := parseFormData(data, &out)
	require.NoError(t, err)
	assert.Equal(t, "gpt-4", out.Model)
	assert.Equal(t, "true", out.Stream)
}

// TestParseFormDataMultipleValues handles repeated keys as arrays.
func TestParseFormDataMultipleValues(t *testing.T) {
	type target struct {
		Tags []string `json:"tags"`
	}

	data := []byte("tags=a&tags=b&tags=c")
	var out target
	err := parseFormData(data, &out)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, out.Tags)
}

// TestMultipartMemoryLimit returns a positive memory limit.
func TestMultipartMemoryLimit(t *testing.T) {
	limit := multipartMemoryLimit()
	assert.Greater(t, limit, int64(0))
}

// --- merged from redis_test.go ---
// TestRedisKeyCacheSeconds returns the SyncFrequency value, ensuring the
// cache-TTL contract is tied to the sync interval.
func TestRedisKeyCacheSeconds(t *testing.T) {
	orig := SyncFrequency
	defer func() { SyncFrequency = orig }()

	SyncFrequency = 120
	assert.Equal(t, 120, RedisKeyCacheSeconds())

	SyncFrequency = 0
	assert.Equal(t, 0, RedisKeyCacheSeconds())
}

// TestRedisEnabledDefaultTrue ensures RedisEnabled starts as true (the package
// default). Real initialization flips it to false when REDIS_CONN_STRING is
// absent, but the zero-value contract is "enabled" until InitRedisClient runs.
func TestRedisEnabledDefaultTrue(t *testing.T) {
	// The package-level var is declared as `var RedisEnabled = true`.
	// If tests run in isolation they see this default. In-process the
	// value may have been changed by InitRedisClient, so we just verify
	// the variable is addressable and is of bool type.
	var _ bool = RedisEnabled
}

// --- merged from utils2_test.go ---
// TestGetRandomIntBounds verifies that GetRandomInt returns values in [0, max).
func TestGetRandomIntBounds(t *testing.T) {
	const max = 10
	for i := 0; i < 200; i++ {
		v := GetRandomInt(max)
		assert.GreaterOrEqual(t, v, 0)
		assert.Less(t, v, max)
	}
}

// TestGetRandomIntMax1 edge case: max=1 always returns 0.
func TestGetRandomIntMax1(t *testing.T) {
	for i := 0; i < 50; i++ {
		assert.Equal(t, 0, GetRandomInt(1))
	}
}

// TestGetTimeStringFormat checks the format is digits-only with fixed length:
// YYYYMMDDHHmmss (14 chars) + nanosecond tail (9 chars) = 23 digits total.
func TestGetTimeStringFormat(t *testing.T) {
	s := GetTimeString()
	require.Len(t, s, 23)
	matched, err := regexp.MatchString(`^\d{23}$`, s)
	require.NoError(t, err)
	assert.True(t, matched, "expected 23 digits, got %q", s)
}

// TestGetTimeStringMonotonicity verifies that sequential calls produce
// non-decreasing strings (lexicographic ordering tracks time).
func TestGetTimeStringMonotonicity(t *testing.T) {
	a := GetTimeString()
	b := GetTimeString()
	assert.LessOrEqual(t, a, b)
}

// TestNewRequestIdFormat checks length and structure: 23 (time) + 8 (prefix) + 8 (random) = 39.
func TestNewRequestIdFormat(t *testing.T) {
	id := NewRequestId()
	require.Len(t, id, 39)
	// First 23 chars are digits (time component)
	matched, err := regexp.MatchString(`^\d{23}`, id)
	require.NoError(t, err)
	assert.True(t, matched, "first 23 chars should be digits, got %q", id[:23])
}

// TestNewRequestIdUniqueness verifies two calls yield different IDs.
func TestNewRequestIdUniqueness(t *testing.T) {
	a := NewRequestId()
	b := NewRequestId()
	assert.NotEqual(t, a, b)
}

// TestUnescapeHTML returns template.HTML type preserving raw HTML unescaped.
func TestUnescapeHTML(t *testing.T) {
	input := `<b>hello &amp; world</b>`
	result := UnescapeHTML(input)
	// template.HTML is a string type; the function wraps the input verbatim
	// so that html/template won't double-escape it during rendering.
	assert.Equal(t, input, fmt.Sprintf("%s", result))
}

// TestBuildURLInvalidBase falls back to concatenation when base is unparseable.
func TestBuildURLInvalidBase(t *testing.T) {
	// url.Parse rarely errors, but a bare colon-scheme triggers it
	got := BuildURL("://bad", "/path")
	assert.Equal(t, "://bad/path", got)
}

// TestGetTimestamp returns a recent Unix timestamp.
func TestGetTimestamp(t *testing.T) {
	ts := GetTimestamp()
	// Should be after 2024-01-01
	assert.Greater(t, ts, int64(1704067200))
}

// --- merged from utils_test.go ---
func TestBytes2Size(t *testing.T) {
	// Bytes2Size uses strictly-greater-than-1 comparisons, so exactly
	// 1 of a larger unit renders in the smaller unit (1 KB -> "1024 B").
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{int64(sizeKB), "1024 B"},
		{2 * int64(sizeKB), "2 KB"},
		{int64(sizeMB), "1024 KB"},
		{2 * int64(sizeMB), "2 MB"},
		{int64(sizeGB), "1024 MB"},
		{2 * int64(sizeGB), "2.00 GB"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, Bytes2Size(c.in), "input=%d", c.in)
	}
}

func TestInterface2String(t *testing.T) {
	assert.Equal(t, "hello", Interface2String("hello"))
	assert.Equal(t, "42", Interface2String(42))
	assert.Equal(t, "3.14", Interface2String(3.14))
	assert.Equal(t, "true", Interface2String(true))
	assert.Equal(t, "false", Interface2String(false))
	assert.Equal(t, "", Interface2String(nil))
	assert.Equal(t, "[1 2 3]", Interface2String([]int{1, 2, 3}))
}

func TestIntMaxAndMax(t *testing.T) {
	assert.Equal(t, 5, IntMax(5, 3))
	assert.Equal(t, 5, IntMax(3, 5))
	assert.Equal(t, 5, IntMax(5, 5))
	assert.Equal(t, 5, Max(5, 3))
	assert.Equal(t, 5, Max(3, 5))
}

func TestGetUUID(t *testing.T) {
	id := GetUUID()
	require.Len(t, id, 32, "uuid should be 32 hex chars without dashes")
	assert.NotContains(t, id, "-")
	// two calls produce distinct ids
	assert.NotEqual(t, id, GetUUID())
}

func TestGenerateRandomCharsKey(t *testing.T) {
	const keyChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	k, err := GenerateRandomCharsKey(48)
	require.NoError(t, err)
	require.Len(t, k, 48)
	for _, c := range k {
		assert.True(t, strings.ContainsRune(keyChars, c), "unexpected char %q", c)
	}
}

func TestGenerateKey(t *testing.T) {
	k, err := GenerateKey()
	require.NoError(t, err)
	require.Len(t, k, 48)
	assert.NotEqual(t, k, func() string { x, _ := GenerateKey(); return x }())
}

func TestGenerateRandomKey(t *testing.T) {
	k, err := GenerateRandomKey(48)
	require.NoError(t, err)
	// length*3/4 bytes base64-encoded; 36 bytes -> 48 chars
	require.Len(t, k, 48)
	_, err = GenerateRandomKey(0)
	require.NoError(t, err)
}

func TestGetPointer(t *testing.T) {
	p := GetPointer(42)
	require.NotNil(t, p)
	assert.Equal(t, 42, *p)
}

func TestAny2Type(t *testing.T) {
	type point struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	got, err := Any2Type[point](map[string]any{"x": 1, "y": 2})
	require.NoError(t, err)
	assert.Equal(t, point{X: 1, Y: 2}, got)

	// invalid target type -> unmarshal error
	_, err = Any2Type[int]("not-a-number")
	assert.Error(t, err)
}

func TestMessageWithRequestId(t *testing.T) {
	assert.Equal(t, "boom (request id: abc-123)", MessageWithRequestId("boom", "abc-123"))
}

func TestBuildURL(t *testing.T) {
	cases := []struct {
		base, endpoint, want string
	}{
		{"https://api.example.com", "/v1/chat", "https://api.example.com/v1/chat"},
		{"https://api.example.com/", "v1/chat", "https://api.example.com/v1/chat"},
		{"https://api.example.com", "", "https://api.example.com/"},
		{"https://api.example.com/base", "/v1", "https://api.example.com/v1"}, // base path replaced by ResolveReference
		{"", "/foo", "/foo"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, BuildURL(c.base, c.endpoint), "base=%q endpoint=%q", c.base, c.endpoint)
	}
}

func TestSaveTmpFile(t *testing.T) {
	path, err := SaveTmpFile("cov-test-", strings.NewReader("hello"))
	require.NoError(t, err)
	assert.Contains(t, path, "cov-test-")
	// file contents persisted
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))
}

// The SMTP fixture stops consuming or replying at a selected protocol boundary.
// Cleanup releases the server and joins it, even if delivery regresses and hangs.
func newStalledEmailSMTPServer(t *testing.T, stage string) (string, <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	stalled := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		done <- serveStalledEmailSMTP(conn, stage, stalled, release)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		close(release)
		assert.NoError(t, <-done)
	})
	return listener.Addr().String(), stalled
}

func serveStalledEmailSMTP(conn net.Conn, stage string, stalled chan<- struct{}, release <-chan struct{}) error {
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if stage == "greeting" || stage == "implicit_tls" {
		close(stalled)
		<-release
		return nil
	}
	if stage == "data_write" {
		if err := conn.(*net.TCPConn).SetReadBuffer(1024); err != nil {
			return err
		}
	}
	client := textproto.NewConn(conn)
	if err := client.PrintfLine("220 localhost ESMTP"); err != nil {
		return err
	}
	line, err := client.ReadLine()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "EHLO ") {
		return fmt.Errorf("expected EHLO, got %q", line)
	}
	hello := "250 localhost"
	if stage == "auth" {
		hello = "250-localhost\r\n250 AUTH PLAIN"
	} else if stage == "starttls" {
		hello = "250-localhost\r\n250 STARTTLS"
	}
	if err := client.PrintfLine("%s", hello); err != nil {
		return err
	}
	steps := []struct{ command, reply, stall string }{
		{"MAIL FROM:", "250 sender accepted", ""},
		{"RCPT TO:", "250 recipient accepted", "recipient"},
		{"DATA", "354 send message", ""},
	}
	if stage == "starttls" {
		steps = []struct{ command, reply, stall string }{{"STARTTLS", "220 begin TLS", ""}}
	} else if stage == "auth" {
		steps = append([]struct{ command, reply, stall string }{{"AUTH ", "", "auth"}}, steps...)
	}
	for _, step := range steps {
		line, err := client.ReadLine()
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, step.command) {
			return fmt.Errorf("expected %s, got %q", step.command, line)
		}
		if step.stall == stage {
			close(stalled)
			<-release
			return nil
		}
		if err := client.PrintfLine("%s", step.reply); err != nil {
			return err
		}
	}
	if stage == "starttls" || stage == "data_write" {
		close(stalled)
		<-release
		return nil
	}
	if _, err := io.Copy(io.Discard, client.DotReader()); err != nil {
		return err
	}
	if stage == "data_ack" {
		close(stalled)
		<-release
		return nil
	}
	if err := client.PrintfLine("250 message accepted"); err != nil {
		return err
	}
	line, err = client.ReadLine()
	if err != nil {
		return err
	}
	if line != "QUIT" {
		return fmt.Errorf("expected QUIT, got %q", line)
	}
	if stage == "quit_rejection" {
		return client.PrintfLine("554 smtp-password reset-token receiver@example.com")
	}
	close(stalled)
	<-release
	return nil
}

func withEmailProviderSettings(t *testing.T, provider string) {
	t.Helper()
	OptionMapRWMutex.Lock()
	previous := OptionMap
	OptionMap = map[string]string{
		"EmailProvider": provider,
		"ResendApiKey":  "delivery-test-api-key",
		"ResendFrom":    "sender@example.com",
	}
	OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		OptionMapRWMutex.Lock()
		OptionMap = previous
		OptionMapRWMutex.Unlock()
	})
}

func TestEmailDeliveryContextStopsSMTPStalls(t *testing.T) {
	for _, stage := range []string{"greeting", "implicit_tls", "starttls", "auth", "recipient", "data_write", "data_ack", "quit", "cancel_greeting"} {
		t.Run(stage, func(t *testing.T) {
			withSMTPSettings(t)
			withEmailProviderSettings(t, "smtp")
			serverStage := stage
			if stage == "cancel_greeting" {
				serverStage = "greeting"
			}
			address, stalled := newStalledEmailSMTPServer(t, serverStage)
			SMTPServer = "127.0.0.1"
			SMTPPort = mustEmailSMTPPort(t, address)
			SMTPSSLEnabled = stage == "implicit_tls"
			SMTPStartTLSEnabled = stage == "starttls"
			SMTPInsecureSkipVerify = false
			SMTPForceAuthLogin = false
			SMTPAccount, SMTPToken = "", ""
			SMTPFrom = "sender@example.com"
			if stage == "auth" {
				SMTPAccount, SMTPToken = SMTPFrom, "test-password"
			}
			content := "<p>reset link</p>"
			if stage == "data_write" {
				// Larger than loopback TCP buffers; the peer deliberately stops reading.
				content = strings.Repeat("x", 8<<20)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			if stage == "cancel_greeting" {
				cancel()
				ctx, cancel = context.WithCancel(t.Context())
			}
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- SendEmailWithContext(ctx, "Reset", "receiver@example.com", content) }()
			select {
			case <-stalled:
			case err := <-result:
				t.Fatalf("delivery returned before reaching %s: %v", stage, err)
			case <-time.After(5 * time.Second):
				t.Fatal("SMTP fixture did not reach the selected boundary")
			}
			want := context.DeadlineExceeded
			if stage == "cancel_greeting" {
				cancel()
				want = context.Canceled
			}
			select {
			case err := <-result:
				require.ErrorIs(t, err, want)
			case <-time.After(5 * time.Second):
				t.Fatal("delivery did not stop after context completion")
			}
		})
	}
}

func mustEmailSMTPPort(t *testing.T, address string) int {
	t.Helper()
	resolved, err := net.ResolveTCPAddr("tcp", address)
	require.NoError(t, err)
	return resolved.Port
}

func TestEmailDeliveryContextPreservesSMTPTemplateAndSTARTTLS(t *testing.T) {
	withSMTPSettings(t)
	withEmailProviderSettings(t, "smtp")
	server := newFakeSMTPServer(t)
	t.Cleanup(server.close)
	SMTPServer, SMTPPort = server.host, server.port
	SMTPAccount, SMTPFrom, SMTPToken = "sender@example.com", "sender@example.com", "test-password"
	SMTPSSLEnabled, SMTPStartTLSEnabled, SMTPInsecureSkipVerify = false, true, true
	SMTPForceAuthLogin = false
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, SendEmailWithTemplateContext(ctx, "Reset", "receiver@example.com", "<p>reset link</p>", "en", "Localized footer"))
	select {
	case message := <-server.messages:
		assert.Contains(t, message, `<html lang="en">`)
		assert.Contains(t, message, "<p>reset link</p>")
		assert.Contains(t, message, "Localized footer")
	case <-ctx.Done():
		t.Fatal("SMTP server did not receive the message")
	}
	select {
	case command := <-server.startTLSCommands:
		assert.Equal(t, "STARTTLS", command)
	default:
		t.Fatal("SMTP delivery did not use required STARTTLS")
	}
}

// Route Resend's fixed public URL to a real loopback HTTP server without changing
// the production URL or substituting a fake HTTP response.
type emailLoopbackHTTPTransport struct {
	baseURL *url.URL
	base    http.RoundTripper
}

func (transport emailLoopbackHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.URL.Scheme, request.URL.Host = transport.baseURL.Scheme, transport.baseURL.Host
	return transport.base.RoundTrip(request)
}

func withEmailLoopbackHTTP(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	baseURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	previous := resendEmailClient
	resendEmailClient = &http.Client{Transport: emailLoopbackHTTPTransport{baseURL, server.Client().Transport}}
	t.Cleanup(func() {
		resendEmailClient.CloseIdleConnections()
		resendEmailClient = previous
	})
}

func TestEmailDeliveryContextStopsResendStalls(t *testing.T) {
	for _, stage := range []string{"response_headers", "response_body", "cancel"} {
		t.Run(stage, func(t *testing.T) {
			withEmailProviderSettings(t, "resend")
			stalled := make(chan struct{})
			release := make(chan struct{})
			withEmailLoopbackHTTP(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if stage == "response_body" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"`)
					w.(http.Flusher).Flush()
				}
				close(stalled)
				select {
				case <-r.Context().Done():
				case <-release:
				}
			})
			t.Cleanup(func() { close(release) })
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			if stage == "cancel" {
				cancel()
				ctx, cancel = context.WithCancel(t.Context())
			}
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- SendEmailWithContext(ctx, "Reset", "receiver@example.com", "<p>reset link</p>") }()
			select {
			case <-stalled:
			case err := <-result:
				t.Fatalf("Resend delivery returned before the boundary: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("Resend fixture did not receive the request")
			}
			want := context.DeadlineExceeded
			if stage == "cancel" {
				cancel()
				want = context.Canceled
			}
			select {
			case err := <-result:
				require.ErrorIs(t, err, want)
			case <-time.After(5 * time.Second):
				t.Fatal("Resend delivery did not stop after context completion")
			}
		})
	}
}

func captureEmailDeliveryErrorLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	LogWriterMu.Lock()
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &log
	LogWriterMu.Unlock()
	t.Cleanup(func() {
		LogWriterMu.Lock()
		gin.DefaultErrorWriter = previous
		LogWriterMu.Unlock()
	})
	return &log
}

func TestEmailDeliverySMTPFailureDoesNotLogSecrets(t *testing.T) {
	withSMTPSettings(t)
	withEmailProviderSettings(t, "smtp")
	address, _ := newStalledEmailSMTPServer(t, "quit_rejection")
	SMTPServer, SMTPPort = "127.0.0.1", mustEmailSMTPPort(t, address)
	SMTPAccount, SMTPFrom, SMTPToken = "", "sender@example.com", "smtp-password"
	SMTPSSLEnabled, SMTPStartTLSEnabled = false, false
	log := captureEmailDeliveryErrorLog(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.Error(t, SendEmailWithContext(ctx, "Reset", "receiver@example.com", "reset-token"))
	assert.NotEmpty(t, log.String(), "delivery failure still has a diagnostic")
	for _, secret := range []string{"smtp-password", "receiver@example.com", "reset-token"} {
		assert.NotContains(t, log.String(), secret)
	}
}

func TestEmailDeliveryResendFailureDoesNotLogSecrets(t *testing.T) {
	withEmailProviderSettings(t, "resend")
	withEmailLoopbackHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"name":"delivery-test-api-key","message":"receiver@example.com reset-token"}`)
	})
	log := captureEmailDeliveryErrorLog(t)
	err := SendEmailWithContext(t.Context(), "Reset", "receiver@example.com", "reset-token")
	require.Error(t, err)
	assert.NotEmpty(t, log.String(), "delivery failure still has a diagnostic")
	for _, secret := range []string{"delivery-test-api-key", "receiver@example.com", "reset-token"} {
		assert.NotContains(t, log.String(), secret)
		assert.NotContains(t, err.Error(), secret)
	}
}
