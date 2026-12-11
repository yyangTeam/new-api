package model

import (
	"crypto/hmac"
	"encoding/base64"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const passwordResetFlowPurpose = "password_reset"

type passwordResetFlowState struct {
	EmailHash           string `json:"email_hash"`
	AuthVersion         int64  `json:"auth_version"`
	EmailBindingVersion *int64 `json:"email_binding_version"`
}

func passwordResetEmailHash(email string) string {
	return common.GenerateHMACWithKey([]byte("password-reset-email-v1:"+common.SessionSecret), email)
}

// CreatePasswordResetFlow issues a token for the current password account and
// mailbox binding. It does not change the user or any existing credentials.
func CreatePasswordResetFlow(email string, expiresAt time.Time) (string, *User, error) {
	email = NormalizeEmail(email)
	user, err := GetUniqueUserByEmail(email)
	if err != nil {
		return "", nil, err
	}
	if user.Status != common.UserStatusEnabled || user.Password == "" || user.AuthVersion <= 0 || user.EmailBindingVersion < 0 {
		return "", nil, ErrAuthFlowInvalid
	}
	payload, err := common.Marshal(passwordResetFlowState{
		EmailHash:           passwordResetEmailHash(email),
		AuthVersion:         user.AuthVersion,
		EmailBindingVersion: &user.EmailBindingVersion,
	})
	if err != nil {
		return "", nil, err
	}
	token, _, err := CreateAuthFlow(AuthFlowCreate{
		Purpose:   passwordResetFlowPurpose,
		UserId:    user.Id,
		Payload:   string(payload),
		ExpiresAt: expiresAt,
	})
	if err != nil {
		return "", nil, err
	}
	return token, user, nil
}

// CancelPasswordResetFlow invalidates only the token from a failed delivery.
func CancelPasswordResetFlow(token string) error {
	_, err := ConsumeAuthFlow(token, AuthFlowMatch{Purpose: passwordResetFlowPurpose})
	return err
}

// RedeemPasswordResetFlow claims the token, replaces the password and revokes
// old browser sessions in one transaction. No MFA factor is changed and no
// session is issued; the next login still requires the enrolled factors.
func RedeemPasswordResetFlow(email, token, password string) (*User, error) {
	email = NormalizeEmail(email)
	if email == "" || len(token) != base64.RawURLEncoding.EncodedLen(AuthFlowTokenBytes) {
		return nil, ErrAuthFlowInvalid
	}
	match := AuthFlowMatch{Purpose: passwordResetFlowPurpose}
	// Avoid running the password KDF for unrecognized, expired or mismatched
	// tokens. Consumption and all state checks still happen inside the write tx.
	flow, err := GetAuthFlow(token, match)
	if err != nil {
		return nil, err
	}
	var state passwordResetFlowState
	if err := common.UnmarshalJsonStr(flow.Payload, &state); err != nil || flow.UserId <= 0 ||
		state.AuthVersion <= 0 || state.EmailBindingVersion == nil || *state.EmailBindingVersion < 0 ||
		!hmac.Equal([]byte(state.EmailHash), []byte(passwordResetEmailHash(email))) {
		return nil, ErrAuthFlowInvalid
	}
	hash, err := common.HashAccountPassword(password)
	if err != nil {
		return nil, err
	}

	match.UserId = flow.UserId
	var owner User
	var nextVersion int64
	_, err = ConsumeAuthFlowWithAction(token, match, func(tx *gorm.DB, claimed *AuthFlow) error {
		if claimed.Id != flow.Id || claimed.Payload != flow.Payload {
			return ErrAuthFlowInvalid
		}
		if err := lockForUpdate(tx).First(&owner, flow.UserId).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAuthFlowInvalid
			}
			return err
		}
		if owner.Status != common.UserStatusEnabled || owner.Password == "" || NormalizeEmail(owner.Email) != email ||
			owner.AuthVersion != state.AuthVersion || owner.EmailBindingVersion != *state.EmailBindingVersion {
			return ErrAuthFlowInvalid
		}
		// Other active records for the normalized address would make the owner
		// ambiguous. Compare in Go to avoid accent-insensitive DB collations.
		var candidates []User
		if err := tx.Select("id", "email").Where("LOWER(email) = ? AND id <> ?", email, owner.Id).Find(&candidates).Error; err != nil {
			return err
		}
		for _, candidate := range candidates {
			if NormalizeEmail(candidate.Email) == email {
				return ErrAuthFlowInvalid
			}
		}
		if !claimed.ExpiresAt.After(time.Now()) {
			return ErrAuthFlowExpired
		}
		result := tx.Model(&User{}).Where("id = ? AND status = ? AND auth_version = ? AND email_binding_version = ? AND email = ?",
			owner.Id, common.UserStatusEnabled, state.AuthVersion, *state.EmailBindingVersion, owner.Email).
			Update("password", hash)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrAuthFlowInvalid
		}
		next, err := IncrementUserAuthVersionWithTx(tx, owner.Id)
		if err != nil {
			return err
		}
		nextVersion = next
		now := time.Now().Unix()
		return tx.Model(&UserSession{}).
			Where("user_id = ? AND status = ? AND user_auth_version < ?", owner.Id, UserSessionStatusActive, nextVersion).
			Updates(map[string]any{"status": UserSessionStatusRevoked, "revoked_at": now, "revoked_reason": "password_reset"}).Error
	})
	if err != nil {
		return nil, err
	}
	// Commit has already succeeded. A publication error must not turn this
	// into a failed reset and withhold the new password from the caller. The
	// in-transaction deny fence protects the old version until caches refresh.
	if err := publishCommittedUserAuthVersion(owner.Id, nextVersion); err != nil {
		common.SysLog(common.LogText("failed to publish password reset auth version (user_id=%d)", owner.Id))
	}
	if err := PublishUserAuthCache(owner.Id); err != nil {
		common.SysLog(common.LogText("failed to refresh password reset user cache (user_id=%d)", owner.Id))
	}
	owner.AuthVersion = nextVersion
	owner.Password = ""
	return &owner, nil
}
