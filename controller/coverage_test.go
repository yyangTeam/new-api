// Fork-added coverage tests for the controller package. Appended here per
// the fork-aware convention (one coverage_test.go per package).
package controller

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDeletedAccountReviewPreservesAccountBoundaries(t *testing.T) {
	for _, action := range []model.DeletedAccountAction{model.DeletedAccountRestore, model.DeletedAccountReleaseEmail} {
		t.Run(string(action), func(t *testing.T) {
			t.Setenv("DELETED_ACCOUNT_RECOVERY_ENABLED", "true")
			previous := common.PasswordLoginEnabled
			common.PasswordLoginEnabled = true
			t.Cleanup(func() { common.PasswordLoginEnabled = previous })
			user, identity := setupSecurityEnrollmentTest(t)
			// Initialize production identifier quoting without changing the audit fixture.
			t.Setenv("LOG_SQL_DSN", "")
			logDB := model.LOG_DB
			require.NoError(t, model.InitLogDB())
			model.LOG_DB = logDB
			for range 2 {
				require.NoError(t, model.DB.AutoMigrate(&model.DeletedAccountCase{}, &model.Token{}))
			}
			const email = "Original@example.com"
			const legacy = "lifecycle-dashboard-credential01"
			require.NoError(t, model.DB.Model(user).Updates(map[string]any{
				"email": email, "github_id": "original-binding", "access_token": legacy,
			}).Error)
			_, pat := createScopedAccessToken(t, user.Id, 0, "profile:read")
			oldKey := &model.Token{UserId: user.Id, Name: "lifecycle-history", Key: "originalLifecycleTestKey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
			require.NoError(t, oldKey.IssueForDashboard(identity, ""))
			relayRouter := gin.New()
			accepted := func(c *gin.Context) { c.Status(http.StatusNoContent) }
			relayRouter.GET("/relay", middleware.TokenAuth(), accepted)
			relayRouter.GET("/read-only", middleware.TokenAuthReadOnly(), accepted)
			checkRelayAccess := func(key string, expected int) {
				for _, path := range []string{"/relay", "/read-only"} {
					req := httptest.NewRequest(http.MethodGet, path, nil)
					req.Header.Set("Authorization", "Bearer sk-"+key)
					response := httptest.NewRecorder()
					relayRouter.ServeHTTP(response, req)
					assert.Equal(t, expected, response.Code, "%s: %s", path, response.Body.String())
				}
			}
			checkRelayAccess(oldKey.Key, http.StatusNoContent)
			reset, _, err := model.CreatePasswordResetFlow(email, time.Now().Add(time.Minute))
			require.NoError(t, err)
			admin := &model.User{Username: "lifecycle-admin", AffCode: "lifecycle-admin", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Password: user.Password}
			require.NoError(t, model.DB.Create(admin).Error)
			bundle, err := service.CreateLoginSession(admin.Id, "password", "127.0.0.1", "lifecycle-test")
			require.NoError(t, err)
			operator, err := service.ParseAccessToken(bundle.AccessToken)
			require.NoError(t, err)
			request := func(handler gin.HandlerFunc, body, proof string, actor service.AuthIdentity) *httptest.ResponseRecorder {
				return securityEnrollmentRequest("POST", "/api/user/deleted-account", body, proof, actor, withAccessTokenID(handler, user.Id))
			}
			var stored model.User
			deleteProof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeAccountDelete}, service.VerificationMethodPassword)
			response := securityEnrollmentRequest("DELETE", "/api/user/self", "", deleteProof, identity, DeleteSelf)
			require.Contains(t, response.Body.String(), `"success":true`)
			require.NoError(t, model.DB.Unscoped().First(&stored, user.Id).Error)
			require.True(t, stored.DeletedAt.Valid)
			version := strconv.FormatInt(stored.SelfDeletionVersion, 10)
			available, err := model.IsEmailAvailable(email, 0)
			require.NoError(t, err)
			require.False(t, available)
			openBody := fmt.Sprintf(`{"action":%q,"deletion_version":%q,"ticket":"support-42"}`, action, version)
			assert.Equal(t, http.StatusBadRequest, request(OpenDeletedAccountCase, openBody, "", identity).Code)
			response = request(OpenDeletedAccountCase, openBody, "", operator)
			var invitation struct {
				Success bool `json:"success"`
				Data    struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &invitation))
			require.True(t, invitation.Success, response.Body.String())
			require.NotEmpty(t, invitation.Data.Token)
			assert.Contains(t, response.Header().Get("Cache-Control"), "no-store")
			var review model.DeletedAccountCase
			require.NoError(t, model.DB.Where("user_id = ?", user.Id).First(&review).Error)
			claimBody := fmt.Sprintf(`{"action":%q,"token":%q,"password":"enrollment-password","consent":true}`, action, invitation.Data.Token)
			assert.Equal(t, http.StatusBadRequest, request(ConfirmDeletedAccount, strings.Replace(claimBody, `"consent":true`, `"consent":false`, 1), "", service.AuthIdentity{}).Code)
			assert.Equal(t, http.StatusBadRequest, request(ConfirmDeletedAccount, strings.Replace(claimBody, "enrollment-password", "wrong-password", 1), "", service.AuthIdentity{}).Code)
			var emailedCode string
			if action == model.DeletedAccountReleaseEmail {
				configureEmailDelivery(t, map[string]string{"EmailProvider": "resend", "ResendApiKey": "test-key", "ResendFrom": "sender@example.com"})
				http.DefaultTransport = emailHTTPTransport(func(r *http.Request) (*http.Response, error) {
					var mail struct {
						To   []string `json:"to"`
						HTML string   `json:"html"`
					}
					require.NoError(t, common.DecodeJson(r.Body, &mail))
					assert.Equal(t, []string{email}, mail.To)
					match := regexp.MustCompile(`<strong>([A-Za-z0-9_-]{43})</strong>`).FindStringSubmatch(mail.HTML)
					require.Len(t, match, 2)
					emailedCode = match[1]
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"mail-test"}`)), Header: make(http.Header)}, nil
				})
			}
			response = request(ConfirmDeletedAccount, claimBody, "", service.AuthIdentity{})
			require.Contains(t, response.Body.String(), `"success":true`)
			assert.Empty(t, response.Header().Get("Set-Cookie"))
			assert.Equal(t, http.StatusBadRequest, request(ConfirmDeletedAccount, claimBody, "", service.AuthIdentity{}).Code)
			caseID := strconv.FormatInt(review.ID, 10)
			completeBody := fmt.Sprintf(`{"action":%q,"deletion_version":%q,"ticket":"support-42","case_id":%q}`, action, version, caseID)
			proofFor := func(scope, ticket string) string {
				ctx, err := common.Marshal(service.DeletedUserContext{UserID: user.Id, DeletionVersion: version, Ticket: ticket, CaseID: caseID})
				require.NoError(t, err)
				return issueSecurityEnrollmentProof(t, operator, service.VerificationOperation{Scope: scope, Context: ctx}, service.VerificationMethodPassword)
			}
			scope := "admin.user.deleted." + string(action)
			assert.Equal(t, http.StatusForbidden, request(CompleteDeletedAccountCase, completeBody, proofFor(scope, "other-ticket"), operator).Code)
			if action == model.DeletedAccountReleaseEmail {
				require.NotEmpty(t, emailedCode)
				assert.NotContains(t, response.Body.String(), emailedCode)
				assert.Equal(t, http.StatusBadRequest, request(CompleteDeletedAccountCase, completeBody, proofFor(scope, "support-42"), operator).Code)
				emailBody := fmt.Sprintf(`{"token":%q}`, emailedCode)
				require.Contains(t, request(ConfirmDeletedAccountEmail, emailBody, "", service.AuthIdentity{}).Body.String(), `"success":true`)
				assert.Equal(t, http.StatusBadRequest, request(ConfirmDeletedAccountEmail, emailBody, "", service.AuthIdentity{}).Code)
			}
			proof := proofFor(scope, "support-42")
			response = request(CompleteDeletedAccountCase, completeBody, proof, operator)
			require.Contains(t, response.Body.String(), `"success":true`)
			assert.Equal(t, http.StatusForbidden, request(CompleteDeletedAccountCase, completeBody, proof, operator).Code)
			stored = model.User{}
			require.NoError(t, model.DB.Unscoped().First(&stored, user.Id).Error)
			assert.Equal(t, user.Username, stored.Username)
			assert.Equal(t, "original-binding", stored.GitHubId)
			assert.Equal(t, user.Password, stored.Password)
			assert.Empty(t, stored.DeletedAccountActions())
			assert.Error(t, oldKey.IssueForDashboard(identity, ""))
			_, _, err = service.ValidateLoginSession(identity)
			assert.Error(t, err)
			checkRelayAccess(oldKey.Key, http.StatusUnauthorized)
			_, err = model.RedeemPasswordResetFlow(email, reset, "new-password")
			assert.Error(t, err)
			legacyOwner, err := model.ValidateAccessToken(legacy)
			require.NoError(t, err)
			assert.Nil(t, legacyOwner)
			var count int64
			require.NoError(t, model.DB.Model(&model.UserAccessToken{}).Where("id = ?", pat.Id).Count(&count).Error)
			assert.Zero(t, count)
			require.NoError(t, model.DB.Model(&model.Token{}).Where("id = ?", oldKey.Id).Count(&count).Error)
			assert.EqualValues(t, 1, count)
			if action == model.DeletedAccountRestore {
				assert.False(t, stored.DeletedAt.Valid)
				assert.Equal(t, email, stored.Email)
				bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "restored")
				require.NoError(t, err)
				fresh, err := service.ParseAccessToken(bundle.AccessToken)
				require.NoError(t, err)
				newKey := &model.Token{UserId: user.Id, Name: "lifecycle-current", Key: "freshLifecycleTestKey", ExpiredTime: -1, UnlimitedQuota: true}
				require.NoError(t, newKey.IssueForDashboard(fresh, ""))
				checkRelayAccess(newKey.Key, http.StatusNoContent)
				found, total, err := model.SearchUserTokens(user.Id, "lifecycle%", "", 0, 10)
				require.NoError(t, err)
				assert.EqualValues(t, 1, total, "fuzzy counts exclude retired generations")
				require.Len(t, found, 1)
				assert.Equal(t, newKey.Id, found[0].Id)
				found, total, err = model.SearchUserTokens(user.Id, "lifecycle-history", "", 0, 10)
				require.NoError(t, err)
				assert.EqualValues(t, 1, total, "exact search retains historical tokens")
				require.Len(t, found, 1)
				assert.Equal(t, oldKey.Id, found[0].Id)
			} else {
				assert.True(t, stored.DeletedAt.Valid)
				assert.Empty(t, stored.Email)
				registerEnabled, passwordRegister, emailVerification, generateToken := common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled, constant.GenerateDefaultToken
				common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled, constant.GenerateDefaultToken = true, true, true, false
				t.Cleanup(func() {
					common.RegisterEnabled, common.PasswordRegisterEnabled, common.EmailVerificationEnabled, constant.GenerateDefaultToken = registerEnabled, passwordRegister, emailVerification, generateToken
				})
				normalized := model.NormalizeEmail(email)
				common.RegisterVerificationCodeWithKey(normalized, "123456", common.EmailVerificationPurpose)
				t.Cleanup(func() { common.DeleteKey(normalized, common.EmailVerificationPurpose) })
				registration := fmt.Sprintf(`{"username":"new-lifecycle-owner","email":%q,"password":"new-account-password","verification_code":"123456"}`, email)
				response := securityEnrollmentRequest(http.MethodPost, "/api/user/register", registration, "", service.AuthIdentity{}, Register)
				require.Contains(t, response.Body.String(), `"success":true`)
				replacement, err := model.GetUniqueUserByEmail(normalized)
				require.NoError(t, err)
				assert.NotEqual(t, user.Id, replacement.Id)
				assert.Equal(t, normalized, replacement.Email)
				_, err = model.RedeemPasswordResetFlow(email, reset, "new-owner-password")
				assert.Error(t, err)
			}
			var audit model.AuditLog
			require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_case_completed").Last(&audit).Error)
			assert.Equal(t, admin.Id, audit.UserId)
			encoded, err := common.Marshal(audit)
			require.NoError(t, err)
			for _, secret := range []string{proof, invitation.Data.Token, "enrollment-password", email} {
				assert.NotContains(t, string(encoded), secret)
			}
		})
	}
}

func TestDeletedAccountReviewRejectsUnverifiedDeletion(t *testing.T) {
	t.Setenv("DELETED_ACCOUNT_RECOVERY_ENABLED", "true")
	previous := common.PasswordLoginEnabled
	common.PasswordLoginEnabled = true
	t.Cleanup(func() { common.PasswordLoginEnabled = previous })
	user, _ := setupSecurityEnrollmentTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.DeletedAccountCase{}))
	operator := &model.User{Username: "support", AffCode: "support", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Password: user.Password}
	require.NoError(t, model.DB.Create(operator).Error)
	bundle, err := service.CreateLoginSession(operator.Id, "password", "127.0.0.1", "support")
	require.NoError(t, err)
	identity, err := service.ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)

	// This tombstone has no self-deletion evidence, even if a legacy audit
	// happens to mention the account and a similarly timed self-deletion.
	_, err = user.Delete()
	require.NoError(t, err)
	var deleted model.User
	require.NoError(t, model.DB.Unscoped().First(&deleted, user.Id).Error)
	require.True(t, deleted.DeletedAt.Valid)
	assert.Empty(t, deleted.DeletedAccountActions())
	_, _, err = model.GetDeletedAccountCases(identity, user.Id)
	assert.ErrorIs(t, err, model.ErrDeletedAccountUnavailable)
	for _, action := range []model.DeletedAccountAction{model.DeletedAccountRestore, model.DeletedAccountReleaseEmail} {
		_, token, err := model.OpenDeletedAccountCase(identity, user.Id, deleted.AuthVersion, action, "support-42")
		assert.ErrorIs(t, err, model.ErrDeletedAccountUnavailable)
		assert.Empty(t, token)
	}
}

func TestAccountBoundPasswordResetRejectsReboundMailboxAndReplay(t *testing.T) {
	user, identity := setupSecurityEnrollmentTest(t)
	const email = "alice@example.com"
	require.NoError(t, model.BindEmailToUser(user, email))
	oldToken, _, err := model.CreatePasswordResetFlow(email, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, model.BindEmailToUser(user, "alice-alternate@example.com"))
	require.NoError(t, model.BindEmailToUser(user, email))
	_, err = model.RedeemPasswordResetFlow(email, oldToken, "must-not-set-this-password")
	assert.ErrorIs(t, err, model.ErrAuthFlowInvalid)
	_, _, err = service.ValidateLoginSession(identity)
	require.NoError(t, err)

	token, _, err := model.CreatePasswordResetFlow(email, time.Now().Add(time.Minute))
	require.NoError(t, err)
	const newPassword = "new-password-for-original-account"
	reset, err := model.RedeemPasswordResetFlow(email, token, newPassword)
	require.NoError(t, err)
	assert.Equal(t, user.Id, reset.Id)
	_, err = model.RedeemPasswordResetFlow(email, token, "must-not-replay")
	assert.ErrorIs(t, err, model.ErrAuthFlowConsumed)
	_, _, err = service.ValidateLoginSession(identity)
	assert.Error(t, err)
	var stored model.User
	require.NoError(t, model.DB.First(&stored, user.Id).Error)
	assert.True(t, common.ValidatePasswordAndHash(newPassword, stored.Password))
}

// ---------------------------------------------------------------------------
// channel.go pure helpers
// ---------------------------------------------------------------------------

func TestParseStatusFilter(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"enabled", common.ChannelStatusEnabled},
		{"ENABLED", common.ChannelStatusEnabled},
		{"1", common.ChannelStatusEnabled},
		{"disabled", 0},
		{"0", 0},
		{"DISABLED", 0},
		{"", -1},
		{"garbage", -1},
		{"2", -1},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, parseStatusFilter(tc.in))
		})
	}
}

func TestEqualStringPtr(t *testing.T) {
	s1, s2 := "a", "a"
	cases := []struct {
		name string
		a, b *string
		want bool
	}{
		{"both nil", nil, nil, true},
		{"a nil", nil, &s1, false},
		{"b nil", &s1, nil, false},
		{"equal", &s1, &s2, true},
		{"unequal", &s1, lo.ToPtr("b"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, equalStringPtr(tc.a, tc.b))
		})
	}
}

func TestMultiKeyActionRequiresSensitiveWrite(t *testing.T) {
	assert.True(t, multiKeyActionRequiresSensitiveWrite("delete_key"))
	assert.True(t, multiKeyActionRequiresSensitiveWrite("delete_disabled_keys"))
	assert.False(t, multiKeyActionRequiresSensitiveWrite("disable_key"))
	assert.False(t, multiKeyActionRequiresSensitiveWrite("enable_key"))
	assert.False(t, multiKeyActionRequiresSensitiveWrite("enable_all_keys"))
	assert.False(t, multiKeyActionRequiresSensitiveWrite("disable_all_keys"))
	assert.False(t, multiKeyActionRequiresSensitiveWrite("get_key_status"))
	assert.False(t, multiKeyActionRequiresSensitiveWrite(""))
}

func TestClearChannelInfo(t *testing.T) {
	t.Run("multi_key channel clears disabled metadata", func(t *testing.T) {
		reason := "boom"
		ts := int64(123)
		ch := &model.Channel{}
		ch.ChannelInfo.IsMultiKey = true
		ch.ChannelInfo.MultiKeyDisabledReason = map[int]string{0: reason}
		ch.ChannelInfo.MultiKeyDisabledTime = map[int]int64{0: ts}

		clearChannelInfo(ch)

		assert.Nil(t, ch.ChannelInfo.MultiKeyDisabledReason)
		assert.Nil(t, ch.ChannelInfo.MultiKeyDisabledTime)
	})

	t.Run("non multi_key channel is a no-op", func(t *testing.T) {
		reason := "boom"
		ch := &model.Channel{}
		ch.ChannelInfo.IsMultiKey = false
		ch.ChannelInfo.MultiKeyDisabledReason = map[int]string{0: reason}

		clearChannelInfo(ch)

		// unchanged because the guard short-circuits when IsMultiKey is false
		assert.Equal(t, reason, ch.ChannelInfo.MultiKeyDisabledReason[0])
	})
}

func TestGetVertexArrayKeys(t *testing.T) {
	t.Run("empty input returns nil keys and indices", func(t *testing.T) {
		keys, indices, err := getVertexArrayKeys("")
		require.NoError(t, err)
		assert.Nil(t, keys)
		assert.Nil(t, indices)
	})

	t.Run("string array is trimmed and empties dropped", func(t *testing.T) {
		keys, indices, err := getVertexArrayKeys(`["  k1  ", "", "k2"]`)
		require.NoError(t, err)
		assert.Equal(t, []string{"k1", "k2"}, keys)
		assert.Equal(t, []int{0, 2}, indices)
	})

	t.Run("object array is JSON-encoded back to a string", func(t *testing.T) {
		keys, indices, err := getVertexArrayKeys(`[{"k":"v"}, {"k":"v2"}]`)
		require.NoError(t, err)
		require.Len(t, keys, 2)
		assert.Equal(t, []int{0, 1}, indices)
		assert.Contains(t, keys[0], `"k":"v"`)
		assert.Contains(t, keys[1], `"k":"v2"`)
	})

	t.Run("invalid JSON returns error", func(t *testing.T) {
		_, _, err := getVertexArrayKeys(`[not json`)
		assert.Error(t, err)
	})

	t.Run("all-empty array returns error", func(t *testing.T) {
		_, _, err := getVertexArrayKeys(`["", "  "]`)
		assert.Error(t, err)
	})
}

// TestValidateChannel locks in the contract of the unified channel validator:
// every provider-specific branch must reject invalid input and accept valid
// input without depending on an HTTP context.
func TestValidateChannel(t *testing.T) {
	t.Run("nil channel errors", func(t *testing.T) {
		require.Error(t, validateChannel(nil, true))
	})

	t.Run("NewAPI channel requires base URL", func(t *testing.T) {
		ch := &model.Channel{Type: constant.ChannelTypeNewAPI}
		err := validateChannel(ch, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "base URL")
	})

	t.Run("add without key errors", func(t *testing.T) {
		ch := &model.Channel{Type: 1}
		err := validateChannel(ch, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "channel cannot be empty")
	})

	t.Run("add with oversized model name errors", func(t *testing.T) {
		huge := strings.Repeat("a", 256)
		ch := &model.Channel{
			Type:   1,
			Key:    "sk-key",
			Models: "gpt-4," + huge,
		}
		err := validateChannel(ch, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Model name is too long")
	})

	t.Run("VertexAI requires Other region JSON with default", func(t *testing.T) {
		ch := &model.Channel{Type: constant.ChannelTypeVertexAi, Key: "k"}
		err := validateChannel(ch, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Deployment region cannot be empty")

		// missing default field
		ch.Other = `{"region2": "us-east1"}`
		err = validateChannel(ch, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "default")

		// malformed JSON
		ch.Other = `not json`
		err = validateChannel(ch, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "valid JSON")

		// valid
		ch.Other = `{"default": "us-central1"}`
		assert.NoError(t, validateChannel(ch, false))
	})

	t.Run("Codex key must be JSON object with access_token and account_id", func(t *testing.T) {
		ch := &model.Channel{Type: constant.ChannelTypeCodex}

		// add path: empty key is rejected by the generic "key required" guard
		// before the Codex-specific JSON check, so use a non-JSON key here.
		err := validateChannel(ch, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "channel cannot be empty")

		// add path: non-JSON non-empty key is rejected by the Codex JSON check
		ch.Key = "raw-key"
		err = validateChannel(ch, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "JSON object")

		// add path: JSON missing access_token
		ch.Key = `{"account_id":"abc"}`
		err = validateChannel(ch, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "access_token")

		// add path: JSON missing account_id
		ch.Key = `{"access_token":"tok"}`
		err = validateChannel(ch, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "account_id")

		// add path: valid
		ch.Key = `{"access_token":"tok","account_id":"abc"}`
		assert.NoError(t, validateChannel(ch, true))

		// update path: empty key is allowed (skipped)
		ch.Key = ""
		assert.NoError(t, validateChannel(ch, false))

		// update path: whitespace-only key is allowed
		ch.Key = "   "
		assert.NoError(t, validateChannel(ch, false))

		// update path: non-JSON non-empty key is rejected
		ch.Key = "raw-key"
		err = validateChannel(ch, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "JSON object")
	})

	t.Run("plain OpenAI channel add with key and short models passes", func(t *testing.T) {
		ch := &model.Channel{Type: 1, Key: "sk-key", Models: "gpt-4,gpt-3.5-turbo"}
		assert.NoError(t, validateChannel(ch, true))
	})
}

// ---------------------------------------------------------------------------
// channel-test.go pure helpers
// ---------------------------------------------------------------------------

func TestNormalizeChannelTestEndpoint(t *testing.T) {
	t.Run("explicit endpoint is trimmed but otherwise preserved", func(t *testing.T) {
		assert.Equal(t, "openai", normalizeChannelTestEndpoint(&model.Channel{}, "openai"))
		// leading/trailing whitespace is trimmed by normalizeChannelTestEndpoint
		assert.Equal(t, "anthropic", normalizeChannelTestEndpoint(&model.Channel{}, "  anthropic "))
	})

	t.Run("Codex channel yields responses endpoint", func(t *testing.T) {
		ch := &model.Channel{Type: constant.ChannelTypeCodex}
		got := normalizeChannelTestEndpoint(ch, "")
		assert.Equal(t, string(constant.EndpointTypeOpenAIResponse), got)
	})

	t.Run("non-Codex channel with no suffix yields empty", func(t *testing.T) {
		ch := &model.Channel{Type: 1}
		assert.Equal(t, "", normalizeChannelTestEndpoint(ch, ""))
	})

	t.Run("nil channel with plain model yields empty", func(t *testing.T) {
		assert.Equal(t, "", normalizeChannelTestEndpoint(nil, ""))
	})
}

func TestShouldUseStreamForAutomaticChannelTest(t *testing.T) {
	assert.True(t, shouldUseStreamForAutomaticChannelTest(&model.Channel{Type: constant.ChannelTypeCodex}))
	assert.False(t, shouldUseStreamForAutomaticChannelTest(&model.Channel{Type: 1}))
	assert.False(t, shouldUseStreamForAutomaticChannelTest(nil))
}

func TestDetectErrorMessageFromJSONBytes(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want string
	}{
		{"empty", nil, ""},
		{"not json", []byte("plain text"), ""},
		{"no error field", []byte(`{"foo":"bar"}`), ""},
		{"error.message", []byte(`{"error":{"message":"boom"}}`), "boom"},
		{"error.error.message nested", []byte(`{"error":{"error":{"message":"deep"}}}`), "deep"},
		{"error string value", []byte(`{"error":"str-msg"}`), "str-msg"},
		{"error null", []byte(`{"error":null}`), ""},
		{"error object without message falls back to raw", []byte(`{"error":{"x":1}}`), `{"x":1}`},
		{"error empty object yields generic", []byte(`{}`), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, detectErrorMessageFromJSONBytes(tc.in))
		})
	}
}

func TestDetectErrorFromTestResponseBody(t *testing.T) {
	t.Run("empty body no error", func(t *testing.T) {
		assert.NoError(t, detectErrorFromTestResponseBody(nil))
	})

	t.Run("json error surfaced", func(t *testing.T) {
		err := detectErrorFromTestResponseBody([]byte(`{"error":{"message":"bad"}}`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bad")
	})

	t.Run("stream data line error surfaced", func(t *testing.T) {
		body := []byte("data: {\"error\":{\"message\":\"stream-fail\"}}\n\ndata: [DONE]\n\n")
		err := detectErrorFromTestResponseBody(body)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "stream-fail")
	})

	t.Run("non-error json body no error", func(t *testing.T) {
		assert.NoError(t, detectErrorFromTestResponseBody([]byte(`{"choices":[]}`)))
	})
}

func TestValidateStreamTestResponseBody(t *testing.T) {
	t.Run("empty errors", func(t *testing.T) {
		err := validateStreamTestResponseBody(nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "empty")
	})

	t.Run("valid first event passes", func(t *testing.T) {
		body := []byte("data: {\"id\":\"x\"}\n\ndata: [DONE]\n\n")
		assert.NoError(t, validateStreamTestResponseBody(body))
	})

	t.Run("only done marker errors", func(t *testing.T) {
		err := validateStreamTestResponseBody([]byte("data: [DONE]\n\n"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not contain")
	})

	t.Run("non-data lines errors", func(t *testing.T) {
		err := validateStreamTestResponseBody([]byte(": comment\n\nsome text"))
		require.Error(t, err)
	})
}

func TestValidateTestResponseBody(t *testing.T) {
	t.Run("non-stream with error returns error", func(t *testing.T) {
		err := validateTestResponseBody([]byte(`{"error":{"message":"x"}}`), false)
		require.Error(t, err)
	})

	t.Run("non-stream clean body passes", func(t *testing.T) {
		assert.NoError(t, validateTestResponseBody([]byte(`{"ok":true}`), false))
	})

	t.Run("stream delegates to stream validator", func(t *testing.T) {
		err := validateTestResponseBody(nil, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "empty")
	})
}

func TestCoerceTestUsage(t *testing.T) {
	t.Run("nil non-stream errors", func(t *testing.T) {
		_, err := coerceTestUsage(nil, false, 0)
		assert.Error(t, err)
	})

	t.Run("nil stream falls back to estimate", func(t *testing.T) {
		u, err := coerceTestUsage(nil, true, 42)
		require.NoError(t, err)
		require.NotNil(t, u)
		assert.Equal(t, 42, u.PromptTokens)
		assert.Equal(t, 42, u.TotalTokens)
	})

	t.Run("default type stream falls back to estimate", func(t *testing.T) {
		u, err := coerceTestUsage("not a usage", true, 7)
		require.NoError(t, err)
		require.NotNil(t, u)
		assert.Equal(t, 7, u.PromptTokens)
	})

	t.Run("default type non-stream errors", func(t *testing.T) {
		_, err := coerceTestUsage("not a usage", false, 0)
		assert.Error(t, err)
	})

	t.Run("pointer usage returned directly", func(t *testing.T) {
		in := &dto.Usage{PromptTokens: 5}
		u, err := coerceTestUsage(in, false, 0)
		require.NoError(t, err)
		assert.Same(t, in, u)
	})

	t.Run("value usage returns copy pointer", func(t *testing.T) {
		in := dto.Usage{PromptTokens: 9, CompletionTokens: 3}
		u, err := coerceTestUsage(in, false, 0)
		require.NoError(t, err)
		require.NotNil(t, u)
		assert.Equal(t, 9, u.PromptTokens)
		assert.Equal(t, 3, u.CompletionTokens)
	})
}

func TestReadTestResponseBody(t *testing.T) {
	t.Run("non-stream reads everything", func(t *testing.T) {
		body := io.NopCloser(bytes.NewReader([]byte("hello world")))
		out, err := readTestResponseBody(body, false)
		require.NoError(t, err)
		assert.Equal(t, "hello world", string(out))
	})

	t.Run("stream is capped at 8KiB", func(t *testing.T) {
		big := bytes.Repeat([]byte("a"), 10*1024)
		body := io.NopCloser(bytes.NewReader(big))
		out, err := readTestResponseBody(body, true)
		require.NoError(t, err)
		assert.Equal(t, 8<<10, len(out))
	})
}

func TestBuildTestRequest(t *testing.T) {
	t.Run("rerank auto-detected from model name", func(t *testing.T) {
		req, ok := buildTestRequest("bge-rerank-v2", "", &model.Channel{Type: 1}, false).(*dto.RerankRequest)
		require.True(t, ok)
		assert.Equal(t, "bge-rerank-v2", req.Model)
	})

	t.Run("embedding auto-detected from model name", func(t *testing.T) {
		req, ok := buildTestRequest("text-embedding-3", "", &model.Channel{Type: 1}, false).(*dto.EmbeddingRequest)
		require.True(t, ok)
		assert.Equal(t, "text-embedding-3", req.Model)
	})

	t.Run("m3e prefix triggers embedding", func(t *testing.T) {
		_, ok := buildTestRequest("m3e-base", "", &model.Channel{Type: 1}, false).(*dto.EmbeddingRequest)
		assert.True(t, ok)
	})

	t.Run("bge substring triggers embedding", func(t *testing.T) {
		_, ok := buildTestRequest("my-bge-model", "", &model.Channel{Type: 1}, false).(*dto.EmbeddingRequest)
		assert.True(t, ok)
	})

	t.Run("codex in name triggers responses request", func(t *testing.T) {
		req, ok := buildTestRequest("codex-1", "", &model.Channel{Type: 1}, false).(*dto.OpenAIResponsesRequest)
		require.True(t, ok)
		assert.Equal(t, "codex-1", req.Model)
	})

	t.Run("explicit embeddings endpoint type", func(t *testing.T) {
		req, ok := buildTestRequest("m", string(constant.EndpointTypeEmbeddings), &model.Channel{Type: 1}, false).(*dto.EmbeddingRequest)
		require.True(t, ok)
		assert.Equal(t, "m", req.Model)
	})

	t.Run("explicit image generation endpoint type", func(t *testing.T) {
		req, ok := buildTestRequest("dall-e-3", string(constant.EndpointTypeImageGeneration), &model.Channel{Type: 1}, false).(*dto.ImageRequest)
		require.True(t, ok)
		assert.Equal(t, "dall-e-3", req.Model)
		assert.Equal(t, "1024x1024", req.Size)
	})

	t.Run("explicit rerank endpoint type", func(t *testing.T) {
		_, ok := buildTestRequest("r", string(constant.EndpointTypeJinaRerank), &model.Channel{Type: 1}, false).(*dto.RerankRequest)
		assert.True(t, ok)
	})

	t.Run("explicit openai-response endpoint type", func(t *testing.T) {
		req, ok := buildTestRequest("resp", string(constant.EndpointTypeOpenAIResponse), &model.Channel{Type: 1}, true).(*dto.OpenAIResponsesRequest)
		require.True(t, ok)
		require.True(t, *req.Stream)
	})

	t.Run("explicit compact endpoint type", func(t *testing.T) {
		_, ok := buildTestRequest("resp", string(constant.EndpointTypeOpenAIResponseCompact), &model.Channel{Type: 1}, false).(*dto.OpenAIResponsesCompactionRequest)
		assert.True(t, ok)
	})

	t.Run("explicit anthropic endpoint type", func(t *testing.T) {
		req, ok := buildTestRequest("claude-3", string(constant.EndpointTypeAnthropic), &model.Channel{Type: 1}, false).(*dto.ClaudeRequest)
		require.True(t, ok)
		assert.Equal(t, "claude-3", req.Model)
	})

	t.Run("explicit gemini endpoint type", func(t *testing.T) {
		req, ok := buildTestRequest("gemini-1.5", string(constant.EndpointTypeGemini), &model.Channel{Type: 1}, false).(*dto.GeminiChatRequest)
		require.True(t, ok)
		require.Len(t, req.Contents, 1)
	})

	t.Run("explicit openai endpoint type non-stream omits stream options", func(t *testing.T) {
		req, ok := buildTestRequest("gpt-4", string(constant.EndpointTypeOpenAI), &model.Channel{Type: 1}, false).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.False(t, *req.Stream)
		assert.Nil(t, req.StreamOptions)
	})

	t.Run("explicit openai endpoint type stream sets include usage", func(t *testing.T) {
		req, ok := buildTestRequest("gpt-4", string(constant.EndpointTypeOpenAI), &model.Channel{Type: 1}, true).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.True(t, *req.Stream)
		require.NotNil(t, req.StreamOptions)
		assert.True(t, req.StreamOptions.IncludeUsage)
	})

	t.Run("default chat request for reasoning-o model uses max_completion_tokens", func(t *testing.T) {
		req, ok := buildTestRequest("o1-preview", "", &model.Channel{Type: 1}, false).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.NotNil(t, req.MaxCompletionTokens)
		assert.Nil(t, req.MaxTokens)
	})

	t.Run("default chat request for thinking non-claude model caps max_tokens", func(t *testing.T) {
		req, ok := buildTestRequest("deepseek-thinking", "", &model.Channel{Type: 1}, false).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.NotNil(t, req.MaxTokens)
		assert.Equal(t, uint(50), *req.MaxTokens)
	})

	t.Run("default chat request for gemini model caps max_tokens at 3000", func(t *testing.T) {
		req, ok := buildTestRequest("gemini-1.5-pro", "", &model.Channel{Type: 1}, false).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.NotNil(t, req.MaxTokens)
		assert.Equal(t, uint(3000), *req.MaxTokens)
	})

	t.Run("default chat request for plain model caps max_tokens at 16", func(t *testing.T) {
		req, ok := buildTestRequest("gpt-4o", "", &model.Channel{Type: 1}, true).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.NotNil(t, req.MaxTokens)
		assert.Equal(t, uint(16), *req.MaxTokens)
		require.True(t, *req.Stream)
		require.NotNil(t, req.StreamOptions)
	})

	t.Run("thinking claude model leaves max_tokens nil", func(t *testing.T) {
		req, ok := buildTestRequest("claude-thinking-1", "", &model.Channel{Type: 1}, false).(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		assert.Nil(t, req.MaxTokens)
	})
}

// ---------------------------------------------------------------------------
// system_update.go pure helpers
// ---------------------------------------------------------------------------

func TestFindAssetURL(t *testing.T) {
	assets := []releaseAsset{
		{Name: "wrong", BrowserDownloadURL: "https://example.com/wrong"},
		{Name: "new-api-v1.2.3", BrowserDownloadURL: "https://example.com/right"},
	}
	assert.Equal(t, "https://example.com/right", findAssetURL(assets, "new-api-v1.2.3"))
	assert.Equal(t, "", findAssetURL(assets, "missing"))
	assert.Equal(t, "", findAssetURL(nil, "anything"))
}

func TestBuildReleasesURL(t *testing.T) {
	oldBase := common.UpdateCheckApiBase
	oldRepo := common.UpdateCheckRepo
	t.Cleanup(func() {
		common.UpdateCheckApiBase = oldBase
		common.UpdateCheckRepo = oldRepo
	})

	common.UpdateCheckApiBase = "https://api.github.com"
	common.UpdateCheckRepo = "org/repo"
	assert.Equal(t, "https://api.github.com/repos/org/repo/releases/latest", buildReleasesURL("/releases/latest"))

	// trailing slash on base is trimmed
	common.UpdateCheckApiBase = "https://api.github.com/"
	assert.Equal(t, "https://api.github.com/repos/org/repo/releases/tags/v1", buildReleasesURL("/releases/tags/v1"))
}

func TestPickAssetName(t *testing.T) {
	// The asset name embeds the running platform and tag; assert the observable
	// contract for each supported platform so the release-workflow naming stays
	// stable. The tag is always present.
	name := pickAssetName("v0.0.1")
	assert.Contains(t, name, "v0.0.1")

	// Names must match the assets published by .github/workflows/release.yml.
	switch {
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		assert.Equal(t, "new-api-v0.0.1", name)
	case runtime.GOOS == "linux" && runtime.GOARCH == "arm64":
		assert.Equal(t, "new-api-arm64-v0.0.1", name)
	case runtime.GOOS == "darwin":
		// The release publishes a single macOS binary; both arches map to it.
		assert.Equal(t, "new-api-macos-v0.0.1", name)
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		assert.Equal(t, "new-api-v0.0.1.exe", name)
	default:
		assert.Equal(t, "new-api-"+runtime.GOOS+"-"+runtime.GOARCH+"-v0.0.1", name)
	}
}

// ---------------------------------------------------------------------------
// oauth.go pure helpers
// ---------------------------------------------------------------------------

func TestProviderParams(t *testing.T) {
	p := providerParams("GitHub")
	assert.Equal(t, "GitHub", p["provider"])
	assert.Len(t, p, 1)
}

func TestOAuthErrorTypesMessages(t *testing.T) {
	assert.Equal(t, "user has been deleted", (&OAuthUserDeletedError{}).Error())
	assert.Equal(t, "registration is disabled", (&OAuthRegistrationDisabledError{}).Error())
	assert.Equal(t, "email is already in use", (&OAuthEmailAlreadyTakenError{}).Error())
}

// ---------------------------------------------------------------------------
// relay.go pure helpers
// ---------------------------------------------------------------------------

func TestAddUsedChannelAppendsAndStores(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("use_channel", []string{"1"})

	service.AppendUsedChannel(c, 7)

	got, ok := c.Get("use_channel")
	require.True(t, ok)
	sl, ok := got.([]string)
	require.True(t, ok)
	assert.Equal(t, []string{"1", "7"}, sl)
}

func TestRespondTaskError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Run("non-429 error passed through as-is", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		orig := &taskdto.TaskError{StatusCode: http.StatusBadGateway, Message: "boom", Code: "x"}
		respondTaskError(c, orig)
		assert.Equal(t, http.StatusBadGateway, w.Code)
		// message unchanged
		assert.Contains(t, w.Body.String(), "boom")
	})

	t.Run("429 message rewritten to saturation hint", func(t *testing.T) {
		require.NoError(t, i18n.Init())
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/relay", nil)
		c.Request.Header.Set("Accept-Language", "en")
		orig := &taskdto.TaskError{StatusCode: http.StatusTooManyRequests, Message: "orig", Code: "x"}
		respondTaskError(c, orig)
		assert.Equal(t, http.StatusTooManyRequests, w.Code)
		// The rewrite lands in the response body; the original error is not mutated.
		assert.Contains(t, w.Body.String(), "at capacity")
		assert.NotContains(t, w.Body.String(), "orig")
		assert.Equal(t, "orig", orig.Message)
	})
}

// ---------------------------------------------------------------------------
// user.go pure helpers (DB-free where possible)
// ---------------------------------------------------------------------------

func TestCanManageTargetRole(t *testing.T) {
	cases := []struct {
		name           string
		myRole, target int
		want           bool
	}{
		{"root manages anyone", common.RoleRootUser, common.RoleCommonUser, true},
		{"root manages admin", common.RoleRootUser, common.RoleAdminUser, true},
		{"admin manages common", common.RoleAdminUser, common.RoleCommonUser, true},
		{"admin cannot manage equal admin", common.RoleAdminUser, common.RoleAdminUser, false},
		{"admin cannot manage root", common.RoleAdminUser, common.RoleRootUser, false},
		{"common cannot manage admin", common.RoleCommonUser, common.RoleAdminUser, false},
		{"common cannot manage equal", common.RoleCommonUser, common.RoleCommonUser, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, canManageTargetRole(tc.myRole, tc.target))
		})
	}
}

func TestCalculateUserPermissions(t *testing.T) {
	t.Run("root has no sidebar_settings and empty modules", func(t *testing.T) {
		p := calculateUserPermissions(common.RoleRootUser)
		assert.False(t, p["sidebar_settings"].(bool))
		mod, ok := p["sidebar_modules"].(map[string]interface{})
		require.True(t, ok)
		assert.Empty(t, mod)
	})

	t.Run("admin has sidebar_settings and admin.setting=false", func(t *testing.T) {
		p := calculateUserPermissions(common.RoleAdminUser)
		assert.True(t, p["sidebar_settings"].(bool))
		mod := p["sidebar_modules"].(map[string]interface{})
		admin := mod["admin"].(map[string]interface{})
		assert.False(t, admin["setting"].(bool))
	})

	t.Run("common user has sidebar_settings and admin=false", func(t *testing.T) {
		p := calculateUserPermissions(common.RoleCommonUser)
		assert.True(t, p["sidebar_settings"].(bool))
		mod := p["sidebar_modules"].(map[string]interface{})
		// admin entry is a bool false, not a map
		assert.Equal(t, false, mod["admin"])
	})
}

func TestGenerateDefaultSidebarConfig(t *testing.T) {
	t.Run("root config includes admin.setting=true", func(t *testing.T) {
		cfg := generateDefaultSidebarConfig(common.RoleRootUser)
		require.NotEmpty(t, cfg)
		assert.Contains(t, cfg, `"chat"`)
		assert.Contains(t, cfg, `"console"`)
		assert.Contains(t, cfg, `"personal"`)
		assert.Contains(t, cfg, `"admin"`)
		assert.Contains(t, cfg, `"setting":true`)
	})

	t.Run("admin config includes admin.setting=false", func(t *testing.T) {
		cfg := generateDefaultSidebarConfig(common.RoleAdminUser)
		require.NotEmpty(t, cfg)
		assert.Contains(t, cfg, `"admin"`)
		// admin block present with setting:false
		assert.Contains(t, cfg, `"setting":false`)
	})

	t.Run("common user config has no admin block", func(t *testing.T) {
		cfg := generateDefaultSidebarConfig(common.RoleCommonUser)
		require.NotEmpty(t, cfg)
		assert.NotContains(t, cfg, `"admin"`)
		assert.Contains(t, cfg, `"chat"`)
		assert.Contains(t, cfg, `"console"`)
		assert.Contains(t, cfg, `"personal"`)
	})
}

func TestLoginMethodFromContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Each case pairs a request URL with the route template it should match.
	// gin's test context does not populate FullPath, so we replay the request
	// through a throwaway engine that has the template registered; the matched
	// route sets FullPath and params on the context.
	cases := []struct {
		name     string
		template string
		url      string
		want     string
	}{
		{"password login", "/api/user/login", "/api/user/login", "password"},
		{"2fa login", "/api/user/login/2fa", "/api/user/login/2fa", "2fa"},
		{"passkey finish", "/api/user/passkey/login/finish", "/api/user/passkey/login/finish", "passkey"},
		{"wechat oauth", "/api/oauth/wechat", "/api/oauth/wechat", "wechat"},
		{"telegram login", "/api/oauth/telegram/login", "/api/oauth/telegram/login", "telegram"},
		{"generic oauth provider", "/api/oauth/:provider", "/api/oauth/discord", "oauth:discord"},
		{"unknown path", "/api/unknown", "/api/unknown", "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			var got string
			r.Handle(http.MethodPost, tc.template, func(c *gin.Context) {
				// Read FullPath synchronously inside the handler; gin sets it
				// before dispatching, and reading it here avoids Copy() which
				// drops the unexported fullPath field.
				got = loginMethodFromContext(c)
			})
			req := httptest.NewRequest(http.MethodPost, tc.url, nil)
			r.ServeHTTP(httptest.NewRecorder(), req)
			assert.Equal(t, tc.want, got)
		})
	}
}

// ---------------------------------------------------------------------------
// channel.go DB-backed helpers (status filter applied to a real query)
// ---------------------------------------------------------------------------

// TestApplyChannelStatusFilterAndBuildChannelListQuery exercises the GORM
// query shaping helpers against the SQLite fixture, locking in that the
// enabled/disabled/all filter branches produce distinct WHERE clauses.
func TestApplyChannelStatusFilterAndBuildChannelListQuery(t *testing.T) {
	db := setupIntegrationDB(t)

	seed := []*model.Channel{
		{Name: "enabled-a", Type: 1, Status: common.ChannelStatusEnabled, Group: "default", CreatedTime: common.GetTimestamp()},
		{Name: "enabled-b", Type: 2, Status: common.ChannelStatusEnabled, Group: "default", CreatedTime: common.GetTimestamp()},
		{Name: "disabled-a", Type: 1, Status: common.ChannelStatusManuallyDisabled, Group: "default", CreatedTime: common.GetTimestamp()},
	}
	for _, ch := range seed {
		require.NoError(t, db.Create(ch).Error)
	}

	t.Run("enabled filter returns only enabled channels", func(t *testing.T) {
		var got []*model.Channel
		err := applyChannelStatusFilter(db.Model(&model.Channel{}), common.ChannelStatusEnabled).Find(&got).Error
		require.NoError(t, err)
		assert.Len(t, got, 2)
		for _, ch := range got {
			assert.Equal(t, common.ChannelStatusEnabled, ch.Status)
		}
	})

	t.Run("disabled filter returns only non-enabled channels", func(t *testing.T) {
		var got []*model.Channel
		err := applyChannelStatusFilter(db.Model(&model.Channel{}), 0).Find(&got).Error
		require.NoError(t, err)
		assert.Len(t, got, 1)
		assert.Equal(t, "disabled-a", got[0].Name)
	})

	t.Run("all filter returns every channel", func(t *testing.T) {
		var got []*model.Channel
		err := applyChannelStatusFilter(db.Model(&model.Channel{}), -1).Find(&got).Error
		require.NoError(t, err)
		assert.Len(t, got, 3)
	})

	t.Run("buildChannelListQuery composes status and type filter", func(t *testing.T) {
		// empty group short-circuits ApplyChannelGroupFilter (commonGroupCol is
		// not initialized in the test fixture), so we exercise the status + type
		// composition path which is the load-bearing logic of buildChannelListQuery.
		// enabled + type 1 -> only enabled-a
		var got []*model.Channel
		err := buildChannelListQuery("", common.ChannelStatusEnabled, 1).Find(&got).Error
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "enabled-a", got[0].Name)
	})

	t.Run("buildChannelListQuery negative type filter ignores type", func(t *testing.T) {
		var got []*model.Channel
		err := buildChannelListQuery("", common.ChannelStatusEnabled, -1).Find(&got).Error
		require.NoError(t, err)
		assert.Len(t, got, 2)
	})
}

// ---------------------------------------------------------------------------
// relay.go getChannel: nil ChannelMeta short-circuit (no external service)
// ---------------------------------------------------------------------------

// TestGetChannelNilChannelMetaBuildsStubFromContext exercises the early-return
// branch of getChannel: when ChannelMeta is nil (e.g. a websocket/realtime
// request whose channel was already resolved by middleware), the function
// must synthesize a *model.Channel from context keys and return it without
// calling the channel cache.
func TestGetChannelNilChannelMetaBuildsStubFromContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("channel_id", 5)
	c.Set("channel_type", 1)
	c.Set("channel_name", "stub")
	c.Set("auto_ban", false)

	// Real RelayInfo with ChannelMeta left nil takes the early-return path.
	info := &relaycommon.RelayInfo{}

	ch, apiErr := getChannel(c, info, nil)
	require.Nil(t, apiErr)
	require.NotNil(t, ch)
	assert.Equal(t, 5, ch.Id)
	assert.Equal(t, 1, ch.Type)
	assert.Equal(t, "stub", ch.Name)
	require.NotNil(t, ch.AutoBan)
	// auto_ban=false maps to AutoBan=0
	assert.Equal(t, 0, *ch.AutoBan)
}

// TestGetChannelNilChannelMetaAutoBanTrue flips the auto_ban flag so the
// AutoBan pointer is set to 1, covering the other side of the ternary.
func TestGetChannelNilChannelMetaAutoBanTrue(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("channel_id", 8)
	c.Set("channel_type", 2)
	c.Set("channel_name", "stub2")
	c.Set("auto_ban", true)

	info := &relaycommon.RelayInfo{}
	ch, apiErr := getChannel(c, info, nil)
	require.Nil(t, apiErr)
	require.NotNil(t, ch)
	assert.Equal(t, 1, *ch.AutoBan)
}

func TestAccountSecurityEmailResendUsesLocalizedTemplate(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousSystemName := common.SystemName
	common.SystemName = "New API"
	t.Cleanup(func() { common.SystemName = previousSystemName })

	for _, tc := range []struct {
		name        string
		lang        string
		defaultLang string
		htmlLang    string
		footer      string
	}{
		{"English", "en", "", "en", "This email was sent automatically by New API. Please do not reply."},
		{"Simplified Chinese", "zhCN", "", "zh-CN", "此邮件由 New API 系统自动发送，请勿直接回复"},
		{"Traditional Chinese", "zhTW", "", "zh-TW", "此郵件由 New API 系統自動發送，請勿直接回覆"},
		{"Unspecified language", "", "zh-CN", "zh-CN", "此邮件由 New API 系统自动发送，请勿直接回复"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.defaultLang != "" {
				previousDefaultLang := common.DefaultLanguage
				common.DefaultLanguage = tc.defaultLang
				t.Cleanup(func() { common.DefaultLanguage = previousDefaultLang })
			}
			configureEmailDelivery(t, map[string]string{
				"EmailProvider": "resend",
				"ResendApiKey":  "test-key",
				"ResendFrom":    "sender@example.com",
			})
			var sentHTML string
			http.DefaultTransport = emailHTTPTransport(func(request *http.Request) (*http.Response, error) {
				var payload struct {
					HTML string `json:"html"`
				}
				require.NoError(t, common.DecodeJson(request.Body, &payload))
				sentHTML = payload.HTML
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"id":"email-test-id"}`)),
					Header:     make(http.Header),
				}, nil
			})

			require.NoError(t, service.NotifyAccountSecurityChange(tc.lang, "one@example.com", i18n.MsgSecurityEventPasswordUpdated))
			assert.Contains(t, sentHTML, `<!DOCTYPE html>`)
			assert.Contains(t, sentHTML, `<html lang="`+tc.htmlLang+`">`)
			assert.Contains(t, sentHTML, tc.footer)
			assert.Contains(t, sentHTML, i18n.Translate(tc.lang, i18n.MsgEmailSecurityNoticeAdvice))
			assert.Equal(t, 1, strings.Count(sentHTML, `<!DOCTYPE html>`))
		})
	}
}

func TestAccountSecurityEmailSMTPUsesLocalizedTemplate(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousSystemName := common.SystemName
	common.SystemName = "New API"
	t.Cleanup(func() { common.SystemName = previousSystemName })
	configureEmailDelivery(t, map[string]string{"EmailProvider": "smtp"})
	mailbox := newSecurityMailbox(t)

	require.NoError(t, service.NotifyAccountSecurityChange("en", "one@example.com", i18n.MsgSecurityEventPasswordUpdated))
	mailbox.mutex.Lock()
	messages := append([]string(nil), mailbox.mail["one@example.com"]...)
	mailbox.mutex.Unlock()
	require.Len(t, messages, 1)
	assert.Contains(t, messages[0], `<html lang="en">`)
	assert.Contains(t, messages[0], "This email was sent automatically by New API. Please do not reply.")
	assert.Contains(t, messages[0], i18n.Translate("en", i18n.MsgEmailSecurityNoticeAdvice))
	assert.Equal(t, 1, strings.Count(messages[0], `<!DOCTYPE html>`))
}

// ---------------------------------------------------------------------------
// token.go batch create/update — preserve the per-token quota-query switch
// and the security audit that single-token routes already had.
// ---------------------------------------------------------------------------

// TestBatchCreateDefaultsAllowUserQuotaQuery locks in the merge requirement that
// batch-created tokens inherit the same quota-query default as single-token
// creation: on unless the caller explicitly turns it off.
func TestBatchCreateDefaultsAllowUserQuotaQuery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field any // nil omits allow_user_quota_query from the request
		want  bool
	}{
		{name: "omitting the field defaults on like single-token create", want: true},
		{name: "explicit false keeps it off", field: false},
		{name: "explicit true turns it on", field: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, identity := setupSecurityEnrollmentTest(t)
			db := model.DB
			require.NoError(t, db.AutoMigrate(&model.Token{}))
			body := map[string]any{
				"names":           []string{"batch-quota"},
				"expired_time":    -1,
				"unlimited_quota": true,
				"group":           "default",
			}
			if tc.field != nil {
				body["allow_user_quota_query"] = tc.field
			}
			payload, err := common.Marshal(body)
			require.NoError(t, err)
			recorder := securityEnrollmentRequest(http.MethodPost, "/api/token/batch/create", string(payload), "", identity, CreateTokenBatch)

			response := decodeAPIResponse(t, recorder)
			require.True(t, response.Success, response.Message)

			var saved model.Token
			require.NoError(t, db.Where("name = ?", "batch-quota").First(&saved).Error)
			assert.Equal(t, tc.want, saved.AllowUserQuotaQuery)
		})
	}
}

// TestBatchUpdateAllowUserQuotaQuerySelective locks in that batch update only
// touches the quota-query switch when the caller sends it; an omitted field
// preserves each token's existing value, matching single-token update.
func TestBatchUpdateAllowUserQuotaQuerySelective(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seeding bool // initial AllowUserQuotaQuery on the seeded token
		field   any  // nil omits allow_user_quota_query from the batch update
		want    bool
	}{
		{name: "turning it on changes an off token", seeding: false, field: true, want: true},
		{name: "turning it off changes an on token", seeding: true, field: false},
		{name: "omitting it leaves an on token unchanged", seeding: true, want: true},
		{name: "omitting it leaves an off token unchanged", seeding: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupTokenControllerTestDB(t)
			token := seedToken(t, db, 1, "batch-update", "batch-update-key")
			require.NoError(t, db.Model(token).Update("allow_user_quota_query", tc.seeding).Error)

			body := map[string]any{"ids": []int{token.Id}}
			if tc.field != nil {
				body["allow_user_quota_query"] = tc.field
			} else {
				// The batch endpoint rejects an empty update, so send an unchanged
				// group alongside the omitted quota field to exercise the selective path.
				body["group"] = "default"
			}
			ctx, recorder := newAuthenticatedContext(t, http.MethodPut, "/api/token/batch", body, 1)
			UpdateTokenBatch(ctx)

			response := decodeAPIResponse(t, recorder)
			require.True(t, response.Success, response.Message)

			var saved model.Token
			require.NoError(t, db.Where("id = ?", token.Id).First(&saved).Error)
			assert.Equal(t, tc.want, saved.AllowUserQuotaQuery)
		})
	}
}

func setupBatchTokenAuditRouter(t *testing.T) (*gin.Engine, int, string) {
	t.Helper()
	user, _ := setupSecurityEnrollmentTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Token{}))
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "token-audit-test")
	require.NoError(t, err)
	router := gin.New()
	tokenRoutes := router.Group("/api/token", middleware.UserAuth(), middleware.TokenOperationAudit())
	tokenRoutes.POST("/batch/create", CreateTokenBatch)
	tokenRoutes.PUT("/batch", UpdateTokenBatch)
	return router, user.Id, bundle.AccessToken
}

// TestBatchTokenRoutesAreAuditedKeyless locks in that the batch create and
// update routes record a security audit entry (closing the merge gap where they
// fell through the audit middleware's default branch) and that the recorded
// params never contain the generated token key.
func TestBatchTokenRoutesAreAuditedKeyless(t *testing.T) {
	t.Run("batch create records a keyless audit entry", func(t *testing.T) {
		router, userID, accessToken := setupBatchTokenAuditRouter(t)
		body, err := common.Marshal(map[string]any{
			"names":           []string{"audit-batch"},
			"expired_time":    -1,
			"unlimited_quota": true,
			"group":           "default",
		})
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, "/api/token/batch/create", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+accessToken)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)

		response := decodeAPIResponse(t, recorder)
		require.True(t, response.Success, recorder.Body.String())

		var events []model.AuditLog
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND action = ?", userID, "token.create_batch").Find(&events).Error)
		require.Len(t, events, 1, "POST /api/token/batch/create must record exactly one audit entry")
		entry := events[0]
		assert.True(t, entry.Success)
		assert.Equal(t, "token.create_batch", entry.Action)

		var created model.Token
		require.NoError(t, model.DB.Where("name = ?", "audit-batch").First(&created).Error)
		require.NotNil(t, entry.Other.Op)
		paramsJSON, err := common.Marshal(entry.Other.Op.Params)
		require.NoError(t, err)
		assert.JSONEq(t, `{"total":1,"created":1,"failed":0}`, string(paramsJSON))
		assert.NotContains(t, string(paramsJSON), created.Key)
		assert.NotContains(t, entry.Content, created.Key)
	})

	t.Run("batch update records a keyless audit entry", func(t *testing.T) {
		router, userID, accessToken := setupBatchTokenAuditRouter(t)
		owned := seedToken(t, model.DB, userID, "audit-owned", "audit-owned-key-secret")
		body, err := common.Marshal(map[string]any{"ids": []int{owned.Id}, "group": "default"})
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPut, "/api/token/batch", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+accessToken)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)

		response := decodeAPIResponse(t, recorder)
		require.True(t, response.Success, recorder.Body.String())

		var events []model.AuditLog
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND action = ?", userID, "token.update_batch").Find(&events).Error)
		require.Len(t, events, 1, "PUT /api/token/batch must record exactly one audit entry")
		entry := events[0]
		assert.True(t, entry.Success)
		assert.Equal(t, "token.update_batch", entry.Action)

		require.NotNil(t, entry.Other.Op)
		paramsJSON, err := common.Marshal(entry.Other.Op.Params)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"total":1,"requested_ids":[%d],"count":1}`, owned.Id), string(paramsJSON))
		assert.NotContains(t, string(paramsJSON), owned.Key)
		assert.NotContains(t, entry.Content, owned.Key)
	})
}

// ---------------------------------------------------------------------------
// update_check.go — restore upstream RC/Beta detection through the dev proxy.
// The proxy must return the published releases LIST (including pre-releases),
// not GitHub's /releases/latest which excludes them, so the dashboard can
// surface a newer RC/Beta than the latest stable release.
// ---------------------------------------------------------------------------

func TestGetLatestReleaseProxiesReleaseListWithPrereleases(t *testing.T) {
	previousBase, previousRepo := common.UpdateCheckApiBase, common.UpdateCheckRepo
	previousTransport := http.DefaultTransport
	common.UpdateCheckApiBase = "https://update-check-test.example"
	common.UpdateCheckRepo = "test/repo"
	t.Cleanup(func() {
		common.UpdateCheckApiBase, common.UpdateCheckRepo = previousBase, previousRepo
		http.DefaultTransport = previousTransport
	})

	var capturedURL string
	http.DefaultTransport = emailHTTPTransport(func(req *http.Request) (*http.Response, error) {
		capturedURL = req.URL.String()
		// GitHub /releases list shape: a stable release plus a newer pre-release.
		body := `[` +
			`{"tag_name":"v1.0.0","name":"v1.0.0","body":"stable","html_url":"https://example/v1.0.0","published_at":"2026-01-01T00:00:00Z","prerelease":false,"draft":false},` +
			`{"tag_name":"v1.1.0-rc.1","name":"v1.1.0-rc.1","body":"rc","html_url":"https://example/rc","published_at":"2026-02-01T00:00:00Z","prerelease":true,"draft":false}` +
			`]`
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	})

	ctx, recorder := newAuthenticatedContext(t, http.MethodGet, "/api/latest-release", nil, 1)
	GetLatestRelease(ctx)

	var resp struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &resp))
	require.True(t, resp.Success, recorder.Body.String())

	// The proxy must request the releases LIST (per_page=100), not
	// /releases/latest, so pre-release versions reach the dashboard.
	assert.Contains(t, capturedURL, "/repos/test/repo/releases")
	assert.Contains(t, capturedURL, "per_page=100")
	assert.NotContains(t, capturedURL, "/releases/latest")

	// data must be a list (not a single release) carrying prerelease/draft.
	releases, ok := resp.Data.([]any)
	require.True(t, ok, "data must be a release list, got %v", resp.Data)
	require.Len(t, releases, 2)

	var rc map[string]any
	for _, r := range releases {
		if m, ok := r.(map[string]any); ok && m["tag_name"] == "v1.1.0-rc.1" {
			rc = m
		}
	}
	require.NotNil(t, rc, "the pre-release must be present in the proxied list")
	assert.Equal(t, true, rc["prerelease"])
	assert.Equal(t, false, rc["draft"])
}

func setupDeletedAccountClaimTest(t *testing.T, action model.DeletedAccountAction, withMFA bool) (*model.User, *model.DeletedAccountCase, string) {
	t.Helper()
	t.Setenv("DELETED_ACCOUNT_RECOVERY_ENABLED", "true")
	previous := common.PasswordLoginEnabled
	common.PasswordLoginEnabled = true
	t.Cleanup(func() { common.PasswordLoginEnabled = previous })
	user, identity := setupSecurityEnrollmentTest(t)
	t.Setenv("LOG_SQL_DSN", "")
	logDB := model.LOG_DB
	require.NoError(t, model.InitLogDB())
	model.LOG_DB = logDB
	require.NoError(t, model.DB.AutoMigrate(&model.DeletedAccountCase{}))
	require.NoError(t, model.DB.Model(user).Update("email", "Original@example.com").Error)
	if withMFA {
		require.NoError(t, model.DB.Create(&model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
	}
	_, err := model.DeleteUserForSession(identity)
	require.NoError(t, err)
	require.NoError(t, model.DB.Unscoped().First(user, user.Id).Error)
	operator := &model.User{Username: "claim-review-admin", AffCode: "claim-review-admin", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Password: user.Password}
	require.NoError(t, model.DB.Create(operator).Error)
	bundle, err := service.CreateLoginSession(operator.Id, "password", "127.0.0.1", "claim-review-test")
	require.NoError(t, err)
	admin, err := service.ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)
	review, invitation, err := model.OpenDeletedAccountCase(admin, user.Id, user.SelfDeletionVersion, action, "support-claim-42")
	require.NoError(t, err)
	return user, review, invitation
}

func TestDeletedAccountFailedEmailDeliveryAllowsReauthenticatedRetry(t *testing.T) {
	user, review, invitation := setupDeletedAccountClaimTest(t, model.DeletedAccountReleaseEmail, false)
	configureEmailDelivery(t, map[string]string{"EmailProvider": "resend", "ResendApiKey": "test-key", "ResendFrom": "sender@example.com"})
	var proofs []string
	http.DefaultTransport = emailHTTPTransport(func(request *http.Request) (*http.Response, error) {
		var mail struct {
			HTML string `json:"html"`
		}
		require.NoError(t, common.DecodeJson(request.Body, &mail))
		match := regexp.MustCompile(`<strong>([A-Za-z0-9_-]{43})</strong>`).FindStringSubmatch(mail.HTML)
		require.Len(t, match, 2)
		proofs = append(proofs, match[1])
		var authenticated model.AuditLog
		require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_authentication").Last(&authenticated).Error)
		assert.True(t, authenticated.Success, "successful authentication is logged before attempting email delivery")
		assert.Equal(t, user.Id, authenticated.UserId)
		status, body := http.StatusOK, `{"id":"delivered-retry"}`
		if len(proofs) == 1 {
			status, body = http.StatusServiceUnavailable, `{"message":"delivery rejected"}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	router := gin.New()
	router.POST("/api/user/deleted-account/confirm", ConfirmDeletedAccount)
	claim := func(password string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"action":"release_email","token":%q,"password":%q,"consent":true}`, invitation, password)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/user/deleted-account/confirm", strings.NewReader(body)))
		return response
	}
	response := claim("enrollment-password")
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Len(t, proofs, 1)
	var authenticated model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_authentication").Last(&authenticated).Error)
	assert.True(t, authenticated.Success, "authentication success survives failed delivery and claim rollback")
	assert.Equal(t, http.StatusOK, authenticated.Status, "the audit describes the authentication step, not SMTP failure")
	assert.Empty(t, response.Header().Get("Set-Cookie"))
	var pending model.DeletedAccountCase
	require.NoError(t, model.DB.First(&pending, review.ID).Error)
	assert.Zero(t, pending.ClaimedAt)
	assert.Zero(t, pending.ConfirmedAt)
	assert.Equal(t, 1, pending.Attempts)
	assert.LessOrEqual(t, pending.ExpiresAt, review.ExpiresAt)
	_, err := model.GetAuthFlow(invitation, model.AuthFlowMatch{Purpose: "deleted_account_invite", Intent: "release_email"})
	require.NoError(t, err)
	assert.Error(t, model.ConfirmDeletedAccountEmail(proofs[0]), "a late delivery must not publish claimant consent")
	require.Equal(t, http.StatusBadRequest, claim("wrong-password").Code)
	require.Len(t, proofs, 1, "retry must require the password again, not just reopen the mailbox step")
	require.NoError(t, model.DB.First(&pending, review.ID).Error)
	assert.Equal(t, 2, pending.Attempts)
	response = claim("enrollment-password")
	require.Contains(t, response.Body.String(), `"success":true`)
	require.Len(t, proofs, 2)
	assert.NotEqual(t, proofs[0], proofs[1])
	assert.NotContains(t, response.Body.String(), proofs[1])
	assert.Error(t, model.ConfirmDeletedAccountEmail(proofs[0]))
	assert.Error(t, model.CancelDeletedAccountEmailDelivery(invitation, proofs[0]), "a stale failure must not cancel the new claim")
	require.NoError(t, model.ConfirmDeletedAccountEmail(proofs[1]))
	assert.Error(t, model.CancelDeletedAccountEmailDelivery(invitation, proofs[1]), "confirmed consent cannot be reopened")
	require.Equal(t, http.StatusBadRequest, claim("enrollment-password").Code)
	require.NoError(t, model.DB.First(&pending, review.ID).Error)
	assert.Positive(t, pending.ConfirmedAt)
	assert.Equal(t, 3, pending.Attempts)
	var stored model.User
	require.NoError(t, model.DB.Unscoped().First(&stored, user.Id).Error)
	assert.True(t, stored.DeletedAt.Valid)
	assert.Equal(t, "Original@example.com", stored.Email)
}

func TestDeletedAccountFailedEmailDeliveryPreservesMFAAndAttemptBudget(t *testing.T) {
	user, review, invitation := setupDeletedAccountClaimTest(t, model.DeletedAccountReleaseEmail, true)
	configureEmailDelivery(t, map[string]string{"EmailProvider": "resend", "ResendApiKey": "test-key", "ResendFrom": "sender@example.com"})
	calls := 0
	http.DefaultTransport = emailHTTPTransport(func(request *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(`{"message":"delivery rejected"}`)), Header: make(http.Header)}, nil
	})
	code, err := totp.GenerateCode("JBSWY3DPEHPK3PXP", time.Now())
	require.NoError(t, err)
	body := fmt.Sprintf(`{"action":"release_email","token":%q,"password":"enrollment-password","totp_code":%q,"consent":true}`, invitation, code)
	response := securityEnrollmentRequest(http.MethodPost, "/api/user/deleted-account/confirm", body, "", service.AuthIdentity{}, ConfirmDeletedAccount)
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Equal(t, 1, calls)
	// Rollback must not delete the consumed assertion or allow a password-only retry.
	_, _, err = model.ConfirmDeletedAccount(invitation, model.DeletedAccountReleaseEmail, "enrollment-password", code)
	assert.Error(t, err)
	_, _, err = model.ConfirmDeletedAccount(invitation, model.DeletedAccountReleaseEmail, "enrollment-password", "")
	assert.Error(t, err)
	for range 2 {
		_, _, err = model.ConfirmDeletedAccount(invitation, model.DeletedAccountReleaseEmail, "wrong-password", "")
		assert.Error(t, err)
	}
	_, _, err = model.ConfirmDeletedAccount(invitation, model.DeletedAccountReleaseEmail, "enrollment-password", "")
	assert.Error(t, err)
	var pending model.DeletedAccountCase
	require.NoError(t, model.DB.First(&pending, review.ID).Error)
	assert.Equal(t, 5, pending.Attempts, "send failure and all reauthentication failures retain the shared case budget")
	assert.Zero(t, pending.ClaimedAt)
	assert.Zero(t, pending.ConfirmedAt)
	twoFA, err := model.GetTwoFAByUserId(user.Id)
	require.NoError(t, err)
	require.NotNil(t, twoFA)
	assert.True(t, twoFA.IsEnabled)
	assert.Equal(t, "JBSWY3DPEHPK3PXP", twoFA.Secret)
}

func TestDeletedAccountAuthenticationFailuresAreAudited(t *testing.T) {
	user, review, invitation := setupDeletedAccountClaimTest(t, model.DeletedAccountRestore, true)
	router := gin.New()
	router.POST("/api/user/deleted-account/confirm", ConfirmDeletedAccount)
	lockedUntil := time.Now().Add(time.Hour)
	for i, input := range []struct {
		password, code, expectedMethod, expectedCode string
		lock                                         bool
	}{
		{password: "wrong-password", code: "123456", expectedMethod: "password", expectedCode: "invalid_password"},
		{password: "enrollment-password", code: "invalid-totp", expectedMethod: "totp", expectedCode: "invalid_totp"},
		{password: "enrollment-password", code: "123456", expectedMethod: "totp", expectedCode: "totp_locked", lock: true},
		{password: "wrong-password", code: "123456", expectedMethod: "password", expectedCode: "invalid_password"},
		{password: "wrong-password", code: "123456", expectedMethod: "password", expectedCode: "invalid_password"},
		{password: "enrollment-password", code: "123456", expectedMethod: "password", expectedCode: "attempt_limit"},
	} {
		if input.lock {
			require.NoError(t, model.DB.Model(&model.TwoFA{}).Where("user_id = ?", user.Id).Update("locked_until", lockedUntil).Error)
		}
		body := fmt.Sprintf(`{"action":"restore","token":%q,"password":%q,"totp_code":%q,"consent":true}`, invitation, input.password, input.code)
		request := httptest.NewRequest(http.MethodPost, "/api/user/deleted-account/confirm", strings.NewReader(body))
		request.Header.Set("User-Agent", "deleted-account-audit-test")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusBadRequest, response.Code)
		var entry model.AuditLog
		require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_authentication").Last(&entry).Error)
		assert.Equal(t, user.Id, entry.UserId)
		assert.Zero(t, entry.ActorRole, "the invitation does not create an authenticated actor")
		assert.False(t, entry.Success)
		assert.Equal(t, http.StatusBadRequest, entry.Status)
		assert.Equal(t, "192.0.2.1", entry.Ip)
		require.NotNil(t, entry.Other.Op)
		params, err := common.Marshal(entry.Other.Op.Params)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"case_id":%d,"deletion_version":%d,"action":"restore","attempts":%d,"method":%q,"code":%q,"success":false}`, review.ID, review.DeletionVersion, min(i+1, 5), input.expectedMethod, input.expectedCode), string(params))
		require.NotNil(t, entry.Other.AuditInfo)
		assert.Equal(t, http.MethodPost, entry.Other.AuditInfo.Method)
		assert.Equal(t, "/api/user/deleted-account/confirm", entry.Other.AuditInfo.Route)
		encoded, err := common.Marshal(entry)
		require.NoError(t, err)
		for _, secret := range []string{invitation, input.password, input.code, user.Password, "Original@example.com", "JBSWY3DPEHPK3PXP"} {
			assert.NotContains(t, string(encoded), secret)
		}
	}
	var pending model.DeletedAccountCase
	require.NoError(t, model.DB.First(&pending, review.ID).Error)
	assert.Equal(t, 5, pending.Attempts)
	assert.Zero(t, pending.ClaimedAt)
	var events int64
	require.NoError(t, model.LOG_DB.Model(&model.AuditLog{}).Where("action = ?", "user.deleted_account_authentication").Count(&events).Error)
	assert.EqualValues(t, 6, events)
	_, err := model.GetAuthFlow(invitation, model.AuthFlowMatch{Purpose: "deleted_account_invite", Intent: "restore"})
	assert.NoError(t, err, "failed authentication must charge attempts without consuming consent")
}

func TestDeletedAccountClaimRejectsChangedCredentialSnapshot(t *testing.T) {
	for _, change := range []string{"password hash", "auth version", "email", "deletion", "enable MFA", "replace MFA"} {
		t.Run(change, func(t *testing.T) {
			user, review, invitation := setupDeletedAccountClaimTest(t, model.DeletedAccountRestore, change == "replace MFA")
			var patch map[string]any
			switch change {
			case "password hash":
				hash, err := common.HashAccountPassword("enrollment-password")
				require.NoError(t, err)
				patch = map[string]any{"password": hash}
			case "auth version":
				patch = map[string]any{"auth_version": user.AuthVersion + 1}
			case "email":
				patch = map[string]any{"email": "changed@example.com"}
			case "deletion":
				patch = map[string]any{"deleted_at": user.DeletedAt.Time.Add(time.Second)}
			}
			changed := false
			const callback = "test:deleted_account_credential_change"
			require.NoError(t, model.DB.Callback().Query().After("gorm:query").Register(callback, func(db *gorm.DB) {
				if changed || db.Statement.Table != "two_fas" {
					return
				}
				changed = true
				// Commit a credential change after the preliminary SELECTs returned
				// their original snapshots, before claimant consent can be written.
				if change == "enable MFA" {
					require.NoError(t, model.DB.Create(&model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
				} else if change == "replace MFA" {
					require.NoError(t, model.DB.Model(&model.TwoFA{}).Where("user_id = ?", user.Id).Update("secret", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ").Error)
				} else {
					require.NoError(t, model.DB.Unscoped().Model(&model.User{}).Where("id = ?", user.Id).Updates(patch).Error)
				}
			}))
			t.Cleanup(func() { require.NoError(t, model.DB.Callback().Query().Remove(callback)) })
			code, err := totp.GenerateCode("JBSWY3DPEHPK3PXP", time.Now())
			require.NoError(t, err)
			_, _, err = model.ConfirmDeletedAccount(invitation, model.DeletedAccountRestore, "enrollment-password", code)
			require.True(t, changed)
			assert.Error(t, err)
			var pending model.DeletedAccountCase
			require.NoError(t, model.DB.First(&pending, review.ID).Error)
			assert.Equal(t, 1, pending.Attempts)
			assert.Zero(t, pending.ClaimedAt)
			assert.Zero(t, pending.ConfirmedAt)
			_, err = model.GetAuthFlow(invitation, model.AuthFlowMatch{Purpose: "deleted_account_invite", Intent: "restore"})
			assert.NoError(t, err)
		})
	}
}

func TestDeletedAccountRejectedClaimsAreAuditedWithoutClaimantData(t *testing.T) {
	user, review, invitation := setupDeletedAccountClaimTest(t, model.DeletedAccountRestore, false)
	previous := common.PasswordLoginEncryptionEnabled
	t.Cleanup(func() { common.PasswordLoginEncryptionEnabled = previous })
	router := gin.New()
	router.POST("/api/user/deleted-account/confirm", ConfirmDeletedAccount)
	for _, input := range []struct {
		name, body, code string
		encrypted        bool
	}{
		{name: "malformed JSON", body: `{"password":"private-password",`, code: "rejected_request"},
		{name: "invalid invitation", body: `{"token":"private-invitation","action":"restore","password":"private-password","consent":true}`, code: "rejected_request"},
		{name: "unknown invitation", body: fmt.Sprintf(`{"token":%q,"action":"restore","password":"private-password","consent":true}`, strings.Repeat("A", 43)), code: "verification_unavailable"},
		{name: "missing consent", body: fmt.Sprintf(`{"token":%q,"action":"restore","password":"private-password","consent":false}`, invitation), code: "rejected_request"},
		{name: "encrypted password", body: fmt.Sprintf(`{"token":%q,"action":"restore","password_encrypted":"private-ciphertext","encryption_key_id":"private-key-id","consent":true}`, invitation), code: "invalid_encrypted_password", encrypted: true},
	} {
		t.Run(input.name, func(t *testing.T) {
			common.PasswordLoginEncryptionEnabled = input.encrypted
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/user/deleted-account/confirm", strings.NewReader(input.body)))
			require.Equal(t, http.StatusBadRequest, response.Code)
			var entry model.AuditLog
			require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_authentication").Last(&entry).Error)
			assert.Zero(t, entry.UserId, "unverified input cannot identify an audit owner")
			assert.Zero(t, entry.ActorRole)
			assert.False(t, entry.Success)
			assert.Equal(t, http.StatusBadRequest, entry.Status)
			require.NotNil(t, entry.Other.Op)
			params, err := common.Marshal(entry.Other.Op.Params)
			require.NoError(t, err)
			assert.JSONEq(t, fmt.Sprintf(`{"method":"password","code":%q,"success":false}`, input.code), string(params))
			encoded, err := common.Marshal(entry)
			require.NoError(t, err)
			for _, secret := range []string{invitation, strings.Repeat("A", 43), "private-password", "private-invitation", "private-ciphertext", "private-key-id", user.Password, "Original@example.com"} {
				assert.NotContains(t, string(encoded), secret)
			}
		})
	}
	var pending model.DeletedAccountCase
	require.NoError(t, model.DB.First(&pending, review.ID).Error)
	assert.Zero(t, pending.Attempts, "rejected input never reaches credential authentication")
	assert.Zero(t, pending.ClaimedAt)
}

func TestDeletedAccountSuccessfulAuthenticationAndEmailAttemptsAreAudited(t *testing.T) {
	for _, withMFA := range []bool{false, true} {
		t.Run(fmt.Sprintf("mfa_%t", withMFA), func(t *testing.T) {
			user, review, invitation := setupDeletedAccountClaimTest(t, model.DeletedAccountReleaseEmail, withMFA)
			configureEmailDelivery(t, map[string]string{"EmailProvider": "resend", "ResendApiKey": "test-key", "ResendFrom": "sender@example.com"})
			var proof string
			http.DefaultTransport = emailHTTPTransport(func(request *http.Request) (*http.Response, error) {
				var mail struct {
					HTML string `json:"html"`
				}
				require.NoError(t, common.DecodeJson(request.Body, &mail))
				match := regexp.MustCompile(`<strong>([A-Za-z0-9_-]{43})</strong>`).FindStringSubmatch(mail.HTML)
				require.Len(t, match, 2)
				proof = match[1]
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"audit-mail"}`)), Header: make(http.Header)}, nil
			})
			router := gin.New()
			router.POST("/api/user/deleted-account/confirm", ConfirmDeletedAccount)
			router.POST("/api/user/deleted-account/email", ConfirmDeletedAccountEmail)
			code, method := "", "password"
			if withMFA {
				var err error
				code, err = totp.GenerateCode("JBSWY3DPEHPK3PXP", time.Now())
				require.NoError(t, err)
				method = "password_totp"
			}
			body := fmt.Sprintf(`{"action":"release_email","token":%q,"password":"enrollment-password","totp_code":%q,"consent":true}`, invitation, code)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/user/deleted-account/confirm", strings.NewReader(body)))
			require.Contains(t, response.Body.String(), `"success":true`)
			require.NotEmpty(t, proof)
			var authentication model.AuditLog
			require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_authentication").Last(&authentication).Error)
			assert.Equal(t, user.Id, authentication.UserId)
			assert.Zero(t, authentication.ActorRole)
			assert.True(t, authentication.Success)
			assert.Equal(t, http.StatusOK, authentication.Status)
			require.NotNil(t, authentication.Other.Op)
			params, err := common.Marshal(authentication.Other.Op.Params)
			require.NoError(t, err)
			assert.JSONEq(t, fmt.Sprintf(`{"case_id":%d,"deletion_version":%d,"action":"release_email","attempts":1,"method":%q,"code":"verified","success":true}`, review.ID, review.DeletionVersion, method), string(params))
			var flow *model.AuthFlow
			flow, err = model.GetAuthFlow(proof, model.AuthFlowMatch{Purpose: "deleted_account_email"})
			require.NoError(t, err)
			for _, attempt := range []struct {
				name, body, code string
				known, success   bool
			}{
				{name: "malformed", body: `{"token":"private-proof",`, code: "rejected_request"},
				{name: "invalid", body: `{"token":"private-proof"}`, code: "rejected_request"},
				{name: "unknown", body: fmt.Sprintf(`{"token":%q,"case_id":"private-coordinate","action":"private-action"}`, strings.Repeat("A", 43)), code: "verification_unavailable"},
				{name: "expired", body: fmt.Sprintf(`{"token":%q}`, proof), code: "proof_expired", known: true},
				{name: "verified", body: fmt.Sprintf(`{"token":%q}`, proof), code: "verified", known: true, success: true},
				{name: "replayed", body: fmt.Sprintf(`{"token":%q}`, proof), code: "proof_replayed", known: true},
			} {
				if attempt.name == "expired" {
					require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("id = ?", flow.Id).Update("expires_at", time.Now().Add(-time.Minute)).Error)
				} else if attempt.name == "verified" {
					require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("id = ?", flow.Id).Update("expires_at", flow.ExpiresAt).Error)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/user/deleted-account/email", strings.NewReader(attempt.body)))
				status := http.StatusBadRequest
				if attempt.success {
					status = http.StatusOK
				}
				require.Equal(t, status, response.Code, attempt.name)
				var event model.AuditLog
				require.NoError(t, model.LOG_DB.Where("action = ?", "user.deleted_account_email_verification").Last(&event).Error, attempt.name)
				assert.Equal(t, attempt.success, event.Success, attempt.name)
				assert.Equal(t, status, event.Status)
				assert.Zero(t, event.ActorRole)
				require.NotNil(t, event.Other.Op)
				params, err := common.Marshal(event.Other.Op.Params)
				require.NoError(t, err)
				if attempt.known {
					assert.Equal(t, user.Id, event.UserId)
					assert.JSONEq(t, fmt.Sprintf(`{"case_id":%d,"deletion_version":%d,"action":"release_email","method":"email","code":%q,"success":%t}`, review.ID, review.DeletionVersion, attempt.code, attempt.success), string(params))
				} else {
					assert.Zero(t, event.UserId)
					assert.JSONEq(t, fmt.Sprintf(`{"method":"email","code":%q,"success":false}`, attempt.code), string(params))
				}
				encoded, err := common.Marshal([]model.AuditLog{authentication, event})
				require.NoError(t, err)
				for _, secret := range []string{invitation, proof, "enrollment-password", user.Password, "Original@example.com", "JBSWY3DPEHPK3PXP", "private-proof", "private-coordinate", "private-action", strings.Repeat("A", 43)} {
					assert.NotContains(t, string(encoded), secret)
				}
				if code != "" {
					assert.NotContains(t, string(encoded), code)
				}
			}
		})
	}
}

// Single creation must authenticate a durable dashboard credential, bind the
// server-selected owner epoch, and preserve options used by relay requests.
func TestAddTokenThroughUserAuthPreservesIssuanceContracts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		credential string
		quota      string
		ordered    bool
		status     int
	}{
		{name: "browser omitted quota and inherited groups", credential: "browser", status: http.StatusOK},
		{name: "browser false quota and ordered groups", credential: "browser", quota: "false", ordered: true, status: http.StatusOK},
		{name: "scoped PAT true quota and ordered groups", credential: "pat", quota: "true", ordered: true, status: http.StatusOK},
		{name: "validated legacy false quota and inherited groups", credential: "legacy", quota: "false", status: http.StatusOK},
		{name: "restored browser current epoch", credential: "restored", quota: "true", status: http.StatusOK},
		{name: "PAT without write scope cannot issue", credential: "read_pat", status: http.StatusForbidden},
		{name: "unrecognized legacy cannot issue", credential: "invalid_legacy", status: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var user *model.User
			var staleBrowser string
			var historical *model.Token
			if tc.credential == "restored" {
				var review *model.DeletedAccountCase
				var invitation string
				user, review, invitation = setupDeletedAccountClaimTest(t, model.DeletedAccountRestore, false)
				require.NoError(t, model.DB.AutoMigrate(&model.Token{}))
				historical = seedToken(t, model.DB, user.Id, "before-restoration", "historicalSingleCreateKey")
				var oldSession model.UserSession
				require.NoError(t, model.DB.Where("user_id = ?", user.Id).First(&oldSession).Error)
				var err error
				staleBrowser, _, err = service.IssueAccessToken(service.AuthIdentity{UserID: user.Id, SessionID: oldSession.SID, UserAuthVersion: oldSession.UserAuthVersion, SessionVersion: oldSession.Version})
				require.NoError(t, err)
				_, _, err = model.ConfirmDeletedAccount(invitation, model.DeletedAccountRestore, "enrollment-password", "")
				require.NoError(t, err)
				bundle, err := service.CreateLoginSession(review.OpenedBy, "password", "127.0.0.1", "single-create-restoration")
				require.NoError(t, err)
				operator, err := service.ParseAccessToken(bundle.AccessToken)
				require.NoError(t, err)
				version, caseID := strconv.FormatInt(review.DeletionVersion, 10), strconv.FormatInt(review.ID, 10)
				context, err := common.Marshal(service.DeletedUserContext{UserID: user.Id, DeletionVersion: version, Ticket: review.Ticket, CaseID: caseID})
				require.NoError(t, err)
				proof := issueSecurityEnrollmentProof(t, operator, service.VerificationOperation{Scope: service.VerificationScopeDeletedUserRestore, Context: context}, service.VerificationMethodPassword)
				body := fmt.Sprintf(`{"action":"restore","deletion_version":%q,"case_id":%q,"ticket":%q}`, version, caseID, review.Ticket)
				completed := securityEnrollmentRequest(http.MethodPost, "/api/user/deleted-account/complete", body, proof, operator, withAccessTokenID(CompleteDeletedAccountCase, user.Id))
				require.Equal(t, http.StatusOK, completed.Code)
				require.True(t, decodeAPIResponse(t, completed).Success, completed.Body.String())
				user = &model.User{Id: user.Id}
				require.NoError(t, model.DB.First(user, user.Id).Error)
				require.False(t, user.DeletedAt.Valid)
				require.Equal(t, historical.RelayTokenEpoch+1, user.RelayTokenEpoch)
			} else {
				user, _ = setupSecurityEnrollmentTest(t)
				require.NoError(t, model.DB.Model(user).Update("relay_token_epoch", 2).Error)
				user.RelayTokenEpoch = 2
				require.NoError(t, model.PublishUserAuthCache(user.Id))
			}
			// Initialize the production reserved-column quoting for every dialect.
			t.Setenv("LOG_SQL_DSN", "")
			logDB := model.LOG_DB
			require.NoError(t, model.InitLogDB())
			model.LOG_DB = logDB
			require.NoError(t, model.DB.AutoMigrate(&model.Token{}))
			configureTokenAutoGroupsTest(t, "5", `["default","vip"]`)
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","auto":"Auto"}`))

			var credential string
			switch tc.credential {
			case "browser", "restored":
				bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "single-create")
				require.NoError(t, err)
				credential = bundle.AccessToken
			case "pat":
				credential, _ = createScopedAccessToken(t, user.Id, 0, "api_key:write")
			case "read_pat":
				credential, _ = createScopedAccessToken(t, user.Id, 0, "api_key:read")
			case "legacy", "invalid_legacy":
				// Historical dashboard credentials occupy the full CHAR(32) column.
				credential = "0123456789abcdef0123456789abcdef"
				require.False(t, model.LegacyAccessTokensRetired(time.Now().Unix()))
				require.NoError(t, model.DB.Model(user).Update("access_token", credential).Error)
				owner, err := model.ValidateAccessToken(credential)
				require.NoError(t, err)
				require.NotNil(t, owner)
				require.Equal(t, user.Id, owner.Id)
				require.Equal(t, credential, owner.GetAccessToken())
				if tc.credential == "invalid_legacy" {
					credential = "unrecognized-legacy-credential"
				}
			}
			router := gin.New()
			tokens := router.Group("/api/token", middleware.UserAuth(), middleware.TokenOperationAudit())
			tokens.POST("/", AddToken)
			router.GET("/usage", middleware.TokenAuthReadOnly(), GetTokenUsage)
			router.GET("/groups", middleware.TokenAuth(), func(c *gin.Context) {
				c.JSON(http.StatusOK, service.GetRequestAutoGroups(c, user.Group))
			})
			input := map[string]any{
				"name": "single-create", "expired_time": -1, "unlimited_quota": true,
				"group": "auto", "cross_group_retry": true,
				"user_id": user.Id + 100, "key": "attacker-selected-key", "relay_token_epoch": 99,
			}
			if tc.quota != "" {
				input["allow_user_quota_query"] = tc.quota == "true"
			}
			if tc.ordered {
				input["auto_groups"] = []string{"vip", "default"}
			}
			body, err := common.Marshal(input)
			require.NoError(t, err)
			if staleBrowser != "" {
				rejected := accessTokenRequest(router, http.MethodPost, "/api/token/", staleBrowser, "", string(body))
				require.Equal(t, http.StatusUnauthorized, rejected.Code, rejected.Body.String())
			}
			response := accessTokenRequest(router, http.MethodPost, "/api/token/", credential, "", string(body))
			require.Equal(t, tc.status, response.Code, response.Body.String())
			var created []model.Token
			require.NoError(t, model.DB.Where("name = ?", "single-create").Find(&created).Error)
			if tc.status != http.StatusOK {
				require.Empty(t, created, "rejected credentials must not issue relay keys")
				return
			}
			require.True(t, decodeAPIResponse(t, response).Success, response.Body.String())
			require.Len(t, created, 1, "one HTTP create issues exactly one relay key")
			token := created[0]
			assert.Equal(t, user.Id, token.UserId)
			assert.Equal(t, user.RelayTokenEpoch, token.RelayTokenEpoch)
			require.NotEmpty(t, token.Key)
			assert.NotEqual(t, "attacker-selected-key", token.Key)
			assert.NotContains(t, response.Body.String(), token.Key)
			assert.Equal(t, tc.quota != "false", token.AllowUserQuotaQuery)
			assert.True(t, token.CrossGroupRetry)
			if tc.ordered {
				assert.JSONEq(t, `["vip","default"]`, token.AutoGroups)
			} else {
				assert.Empty(t, token.AutoGroups, "omission must inherit, not snapshot global groups")
			}
			// Changing global order must affect inherited keys, not explicit ones.
			require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip"]`))
			groups := accessTokenRequest(router, http.MethodGet, "/groups", "sk-"+token.Key, "", "")
			require.Equal(t, http.StatusOK, groups.Code, groups.Body.String())
			if tc.ordered {
				assert.JSONEq(t, `["vip","default"]`, groups.Body.String())
			} else {
				assert.JSONEq(t, `["vip"]`, groups.Body.String())
			}
			usage := accessTokenRequest(router, http.MethodGet, "/usage", "sk-"+token.Key, "", "")
			require.Equal(t, http.StatusOK, usage.Code, usage.Body.String())
			var usageResponse struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, common.Unmarshal(usage.Body.Bytes(), &usageResponse))
			_, exposesUserQuota := usageResponse.Data["user_quota"]
			assert.Equal(t, tc.quota != "false", exposesUserQuota)
			if historical != nil {
				retired := accessTokenRequest(router, http.MethodGet, "/usage", "sk-"+historical.Key, "", "")
				require.Equal(t, http.StatusUnauthorized, retired.Code, retired.Body.String())
				var unchanged model.Token
				require.NoError(t, model.DB.First(&unchanged, historical.Id).Error)
				assert.Equal(t, historical.RelayTokenEpoch, unchanged.RelayTokenEpoch)
				assert.Equal(t, historical.Key, unchanged.Key)
			}
		})
	}
}
