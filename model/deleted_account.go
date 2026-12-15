package model

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

type DeletedAccountAction string

const (
	DeletedAccountRestore      DeletedAccountAction = "restore"
	DeletedAccountReleaseEmail DeletedAccountAction = "release_email"

	deletedAccountInvitePurpose = "deleted_account_invite"
	deletedAccountEmailPurpose  = "deleted_account_email"
	deletedAccountTOTPPurpose   = "deleted_account_totp"
	deletedAccountInvitationTTL = 30 * time.Minute
	deletedAccountApprovalTTL   = 10 * time.Minute
	deletedAccountAttempts      = 5
)

var (
	ErrDeletedAccountUnavailable = errors.New("Deleted account verification is unavailable or expired.")
	deletedAccountTicketPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

func DeletedAccountRecoveryEnabled() bool {
	// Enabled by default in this fork: deployments are single-instance and
	// upgrade in place, so the staged-rollout concern (older instances that
	// do not enforce the credential epochs) does not apply. Set
	// DELETED_ACCOUNT_RECOVERY_ENABLED=false to disable the ceremony.
	return common.GetEnvOrDefaultBool("DELETED_ACCOUNT_RECOVERY_ENABLED", true) && common.PasswordLoginEnabled
}

func (action DeletedAccountAction) Valid() bool {
	return action == DeletedAccountRestore || action == DeletedAccountReleaseEmail
}

func ValidDeletedAccountTicket(ticket string) bool {
	return deletedAccountTicketPattern.MatchString(ticket)
}

// ParseDeletedAccountCoordinate accepts one canonical representation in JSON
// without rounding database BIGINT values in JavaScript.
func ParseDeletedAccountCoordinate(value string) (int64, bool) {
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0 && value == strconv.FormatInt(id, 10)
}

// DeletedAccountCase records the support decision and explicit claimant consent
// without storing a usable challenge, email address, or authentication secret.
// The completed row is the authoritative audit record, in the same database as users.
type DeletedAccountCase struct {
	ID                  int64                `json:"id,string" gorm:"primaryKey"`
	UserID              int                  `json:"-" gorm:"not null;index:idx_deleted_account_case_owner"`
	DeletionVersion     int64                `json:"-" gorm:"not null;index:idx_deleted_account_case_owner"`
	EmailBindingVersion int64                `json:"-" gorm:"not null"`
	Action              DeletedAccountAction `json:"action" gorm:"size:16;not null"`
	Ticket              string               `json:"ticket" gorm:"size:64;not null"`
	OpenedBy            int                  `json:"-" gorm:"not null"`
	CreatedAt           int64                `json:"-"`
	ExpiresAt           int64                `json:"expires_at" gorm:"not null"`
	Attempts            int                  `json:"-"`
	ClaimedAt           int64                `json:"-"`
	ConfirmedAt         int64                `json:"-"`
	CompletedAt         int64                `json:"-"`
	CompletedBy         int                  `json:"-"`
	AdminProofID        int64                `json:"-"`
}

func (u *User) DeletedAccountActions() []DeletedAccountAction {
	if !DeletedAccountRecoveryEnabled() || !u.DeletedAt.Valid || u.Role != common.RoleCommonUser ||
		u.Status != common.UserStatusEnabled || u.SelfDeletionVersion <= 0 || u.AuthVersion != u.SelfDeletionVersion ||
		!u.DeletedAccountPasswordEligible {
		return nil
	}
	if NormalizeEmail(u.Email) == "" {
		return []DeletedAccountAction{DeletedAccountRestore}
	}
	return []DeletedAccountAction{DeletedAccountRestore, DeletedAccountReleaseEmail}
}

func checkDeletedAccountOperator(tx *gorm.DB, identity AuthSessionIdentity, targetID int) error {
	if !DeletedAccountRecoveryEnabled() || identity.UserID == targetID {
		return ErrDeletedAccountUnavailable
	}
	if _, pat := ParseAccessTokenSessionID(identity.SessionID); pat {
		return ErrDeletedAccountUnavailable
	}
	if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
		return err
	}
	var operator User
	if err := lockForUpdate(tx).Select("id", "role").First(&operator, identity.UserID).Error; err != nil {
		return err
	}
	if operator.Role != common.RoleAdminUser && operator.Role != common.RoleRootUser {
		return ErrDeletedAccountUnavailable
	}
	return nil
}

func deletedAccountWithTx(tx *gorm.DB, userID int, version int64, action DeletedAccountAction) (*User, error) {
	var user User
	if err := lockForUpdate(tx.Unscoped()).First(&user, userID).Error; err != nil {
		return nil, err
	}
	if version > 0 && version != user.SelfDeletionVersion {
		return nil, ErrDeletedAccountUnavailable
	}
	actions := user.DeletedAccountActions()
	if len(actions) == 0 || action != "" && (!action.Valid() || action == DeletedAccountReleaseEmail && len(actions) < 2) {
		return nil, ErrDeletedAccountUnavailable
	}
	// Recheck the current authenticators, not just the deletion snapshot. There
	// is no safe fallback to email, OAuth, or a weaker factor in this ceremony.
	if user.Password == "" {
		return nil, ErrDeletedAccountUnavailable
	}
	var keys int64
	if err := tx.Model(&PasskeyCredential{}).Where("user_id = ?", user.Id).Count(&keys).Error; err != nil {
		return nil, err
	}
	if keys != 0 {
		return nil, ErrDeletedAccountUnavailable
	}
	return &user, nil
}

func GetDeletedAccountCases(identity AuthSessionIdentity, userID int) (int64, []DeletedAccountCase, error) {
	var version int64
	cases := []DeletedAccountCase{}
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := checkDeletedAccountOperator(tx, identity, userID); err != nil {
			return err
		}
		user, err := deletedAccountWithTx(tx, userID, 0, "")
		if err != nil {
			return err
		}
		version = user.SelfDeletionVersion
		return tx.Where("user_id = ? AND deletion_version = ? AND expires_at > ? AND completed_at = 0", userID, version, time.Now().Unix()).
			Order("id DESC").Find(&cases).Error
	})
	return version, cases, err
}

func OpenDeletedAccountCase(identity AuthSessionIdentity, userID int, version int64, action DeletedAccountAction, ticket string) (*DeletedAccountCase, string, error) {
	if version <= 0 || !action.Valid() || !ValidDeletedAccountTicket(ticket) {
		return nil, "", ErrDeletedAccountUnavailable
	}
	var review DeletedAccountCase
	var token string
	err := DB.Transaction(func(tx *gorm.DB) error {
		// The first write serializes opens by target, including on SQLite.
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			if err := tx.Unscoped().Model(&User{}).Where("id = ? AND self_deletion_version = ? AND deleted_at IS NOT NULL", userID, version).
				UpdateColumn("self_deletion_version", gorm.Expr("self_deletion_version")).Error; err != nil {
				return err
			}
		}
		if err := checkDeletedAccountOperator(tx, identity, userID); err != nil {
			return err
		}
		user, err := deletedAccountWithTx(tx, userID, version, action)
		if err != nil {
			return err
		}
		now := time.Now()
		var pending int64
		if err := tx.Model(&DeletedAccountCase{}).Where("user_id = ? AND deletion_version = ? AND action = ? AND expires_at > ? AND completed_at = 0", userID, version, action, now.Unix()).Count(&pending).Error; err != nil {
			return err
		}
		if pending != 0 {
			return ErrDeletedAccountUnavailable
		}
		review = DeletedAccountCase{
			UserID: userID, DeletionVersion: version, EmailBindingVersion: user.EmailBindingVersion,
			Action: action, Ticket: ticket, OpenedBy: identity.UserID, ExpiresAt: now.Add(deletedAccountInvitationTTL).Unix(),
		}
		if err := tx.Create(&review).Error; err != nil {
			return err
		}
		token, _, err = createAuthFlowWithTx(tx, AuthFlowCreate{
			Purpose: deletedAccountInvitePurpose, Intent: string(action), UserId: userID,
			SessionId: strconv.FormatInt(review.ID, 10), ExpiresAt: time.Unix(review.ExpiresAt, 0),
		})
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return &review, token, nil
}

// DeletedAccountAuthenticationError carries only non-secret, server-resolved
// context for auditing claimant failures. The public response remains generic.
type DeletedAccountAuthenticationError struct {
	UserID          int
	CaseID          int64
	DeletionVersion int64
	Action          DeletedAccountAction
	Attempts        int
	Method          string
	Code            string
}

func (e *DeletedAccountAuthenticationError) Error() string {
	return ErrDeletedAccountUnavailable.Error()
}

func (e *DeletedAccountAuthenticationError) Unwrap() error {
	return ErrDeletedAccountUnavailable
}

// DeletedAccountVerification is non-secret, server-resolved audit context. It
// never grants authentication or authorization to the caller.
type DeletedAccountVerification struct {
	UserID          int
	CaseID          int64
	DeletionVersion int64
	Action          DeletedAccountAction
	Attempts        int
	Method          string
	Code            string
}

// ConfirmDeletedAccount authenticates the original claimant without restoring or
// signing in the user. Release-email also requires a fresh mailbox proof.
func ConfirmDeletedAccount(token string, action DeletedAccountAction, password, totp string) (email, emailToken string, err error) {
	return ConfirmDeletedAccountWithAudit(token, action, password, totp, nil)
}

// ConfirmDeletedAccountWithAudit also reports the factors and case verified by
// the committed claim, so authentication can be logged before email delivery.
func ConfirmDeletedAccountWithAudit(token string, action DeletedAccountAction, password, totp string, audit *DeletedAccountVerification) (email, emailToken string, err error) {
	if audit != nil {
		*audit = DeletedAccountVerification{}
	}
	if !DeletedAccountRecoveryEnabled() || !action.Valid() {
		return "", "", ErrDeletedAccountUnavailable
	}
	match := AuthFlowMatch{Purpose: deletedAccountInvitePurpose, Intent: string(action)}
	flow, err := GetAuthFlow(token, match)
	if err != nil {
		return "", "", err
	}
	id, err := strconv.ParseInt(flow.SessionId, 10, 64)
	if err != nil || id <= 0 {
		return "", "", ErrDeletedAccountUnavailable
	}
	// Charge the shared per-case budget before reading or checking any credentials.
	attempt := DB.Model(&DeletedAccountCase{}).Where("id = ? AND user_id = ? AND claimed_at = 0 AND completed_at = 0 AND expires_at > ? AND attempts < ?",
		id, flow.UserId, time.Now().Unix(), deletedAccountAttempts).UpdateColumn("attempts", gorm.Expr("attempts + 1"))
	if attempt.Error != nil {
		return "", "", ErrDeletedAccountUnavailable
	}
	if attempt.RowsAffected != 1 {
		var exhausted DeletedAccountCase
		if err := DB.Where("id = ? AND user_id = ? AND action = ? AND claimed_at = 0 AND completed_at = 0 AND expires_at > ? AND attempts >= ?",
			id, flow.UserId, action, time.Now().Unix(), deletedAccountAttempts).First(&exhausted).Error; err == nil {
			return "", "", &DeletedAccountAuthenticationError{
				UserID: flow.UserId, CaseID: id, DeletionVersion: exhausted.DeletionVersion,
				Action: action, Attempts: exhausted.Attempts, Method: "password", Code: "attempt_limit",
			}
		}
		return "", "", ErrDeletedAccountUnavailable
	}
	var preliminary DeletedAccountCase
	if err := DB.First(&preliminary, id).Error; err != nil {
		return "", "", err
	}
	if preliminary.UserID != flow.UserId || preliminary.Action != action || preliminary.ClaimedAt != 0 || preliminary.CompletedAt != 0 || preliminary.ExpiresAt <= time.Now().Unix() {
		return "", "", ErrDeletedAccountUnavailable
	}
	failure := &DeletedAccountAuthenticationError{
		UserID: flow.UserId, CaseID: id, DeletionVersion: preliminary.DeletionVersion,
		Action: action, Attempts: preliminary.Attempts, Method: "password", Code: "invalid_password",
	}
	if password == "" || len(password) > 512 {
		return "", "", failure
	}
	// Run the memory-hard verifier outside the write transaction. Every attempt
	// is already charged; the transaction below must match this exact credential
	// snapshot before it can consume the invitation or publish claimant consent.
	var original User
	if err := DB.Unscoped().First(&original, flow.UserId).Error; err != nil {
		return "", "", err
	}
	if original.SelfDeletionVersion != preliminary.DeletionVersion || original.EmailBindingVersion != preliminary.EmailBindingVersion ||
		len(original.DeletedAccountActions()) == 0 {
		failure.Code = "credential_state_changed"
		return "", "", failure
	}
	var originalTwoFA TwoFA
	if err := DB.Where("user_id = ? AND is_enabled = ?", original.Id, true).First(&originalTwoFA).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", err
	}
	if original.Password == "" || !common.ValidatePasswordAndHash(password, original.Password) {
		return "", "", failure
	}
	match.UserId, match.SessionId = flow.UserId, flow.SessionId
	originalFlowID := flow.Id
	var authenticated DeletedAccountVerification
	_, err = ConsumeAuthFlowWithAction(token, match, func(tx *gorm.DB, flow *AuthFlow) error {
		var review DeletedAccountCase
		if err := lockForUpdate(tx).First(&review, id).Error; err != nil {
			return err
		}
		if flow.Id != originalFlowID || review.UserID != flow.UserId || review.Action != action || review.ClaimedAt != 0 || review.CompletedAt != 0 || review.ExpiresAt <= time.Now().Unix() {
			return ErrDeletedAccountUnavailable
		}
		user, err := deletedAccountWithTx(tx, review.UserID, review.DeletionVersion, action)
		if err != nil {
			if errors.Is(err, ErrDeletedAccountUnavailable) {
				failure.Code = "credential_state_changed"
				return failure
			}
			return err
		}
		if user.Password != original.Password || user.AuthVersion != original.AuthVersion ||
			user.SelfDeletionVersion != original.SelfDeletionVersion || !user.DeletedAt.Time.Equal(original.DeletedAt.Time) ||
			user.Email != original.Email || user.EmailBindingVersion != original.EmailBindingVersion || user.EmailBindingVersion != review.EmailBindingVersion {
			failure.Code = "credential_state_changed"
			return failure
		}
		var twoFA TwoFA
		err = lockForUpdate(tx).Where("user_id = ? AND is_enabled = ?", user.Id, true).First(&twoFA).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if twoFA.Id != originalTwoFA.Id || twoFA.Secret != originalTwoFA.Secret || twoFA.IsEnabled != originalTwoFA.IsEnabled {
			failure.Method, failure.Code = "totp", "authenticator_state_changed"
			return failure
		}
		if twoFA.Id != 0 {
			failure.Method, failure.Code = "totp", "invalid_totp"
			code, codeErr := common.ValidateNumericCode(totp)
			if twoFA.IsLocked() {
				failure.Code = "totp_locked"
				return failure
			}
			if codeErr != nil || !common.ValidateTOTPCode(twoFA.Secret, code) {
				return failure
			}
			if err := ClaimExternalAuthAssertionWithTx(tx, deletedAccountTOTPPurpose, strconv.Itoa(user.Id)+":"+code, time.Now().Add(2*time.Minute)); err != nil {
				if errors.Is(err, ErrAuthFlowConsumed) {
					failure.Code = "totp_replayed"
					return failure
				}
				return err
			}
		}
		now := time.Now()
		if review.ExpiresAt <= now.Unix() || !flow.ExpiresAt.After(now) {
			return ErrDeletedAccountUnavailable
		}
		expiresAt := min(review.ExpiresAt, now.Add(deletedAccountApprovalTTL).Unix())
		updates := map[string]any{"claimed_at": now.Unix(), "expires_at": expiresAt}
		if action == DeletedAccountReleaseEmail {
			// Preserve the spelling on file for delivery to legacy mailboxes.
			email = strings.TrimSpace(user.Email)
			emailToken, _, err = createAuthFlowWithTx(tx, AuthFlowCreate{
				Purpose: deletedAccountEmailPurpose, UserId: user.Id, SessionId: flow.SessionId, ExpiresAt: time.Unix(expiresAt, 0),
			})
			if err != nil {
				return err
			}
		} else {
			updates["confirmed_at"] = now.Unix()
		}
		if err := tx.Model(&review).Updates(updates).Error; err != nil {
			return err
		}
		if audit != nil {
			method := "password"
			if twoFA.Id != 0 {
				method = "password_totp"
			}
			authenticated = DeletedAccountVerification{
				UserID: user.Id, CaseID: review.ID, DeletionVersion: review.DeletionVersion,
				Action: review.Action, Attempts: review.Attempts, Method: method, Code: "verified",
			}
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if audit != nil {
		*audit = authenticated
	}
	return email, emailToken, nil
}

// CancelDeletedAccountEmailDelivery is only for a failed delivery of the exact
// mailbox proof issued by ConfirmDeletedAccount. Invalidate that proof and roll
// back its unconfirmed claim atomically, allowing the same invitation to retry
// with full password/MFA authentication. Keep the charged attempts, shortened
// approval expiry and consumed TOTP assertion; never reopen a confirmed case or
// let a delayed failure cancel a newer delivery.
func CancelDeletedAccountEmailDelivery(invitationToken, emailToken string) error {
	_, err := ConsumeAuthFlowWithAction(emailToken, AuthFlowMatch{Purpose: deletedAccountEmailPurpose}, func(tx *gorm.DB, proof *AuthFlow) error {
		id, ok := ParseDeletedAccountCoordinate(proof.SessionId)
		if !ok || proof.UserId <= 0 {
			return ErrDeletedAccountUnavailable
		}
		var review DeletedAccountCase
		if err := lockForUpdate(tx).First(&review, id).Error; err != nil {
			return err
		}
		now := time.Now()
		if review.UserID != proof.UserId || review.Action != DeletedAccountReleaseEmail || review.ClaimedAt == 0 ||
			review.ConfirmedAt != 0 || review.CompletedAt != 0 || review.ExpiresAt <= now.Unix() {
			return ErrDeletedAccountUnavailable
		}
		result := applyAuthFlowMatch(tx.Model(&AuthFlow{}), invitationToken, AuthFlowMatch{
			Purpose: deletedAccountInvitePurpose, Intent: string(DeletedAccountReleaseEmail), UserId: proof.UserId, SessionId: proof.SessionId,
		}).Where("consumed_at IS NOT NULL AND expires_at > ?", now).UpdateColumn("consumed_at", nil)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrDeletedAccountUnavailable
		}
		return tx.Model(&review).UpdateColumn("claimed_at", 0).Error
	})
	return err
}

func ConfirmDeletedAccountEmail(token string) error {
	return ConfirmDeletedAccountEmailWithAudit(token, nil)
}

// ConfirmDeletedAccountEmailWithAudit binds audit context to the exact stored
// proof, including expired or consumed proofs. This lookup is only for logging;
// the transaction still independently validates every condition for consent.
func ConfirmDeletedAccountEmailWithAudit(token string, audit *DeletedAccountVerification) error {
	if audit != nil {
		*audit = DeletedAccountVerification{Method: "email", Code: "verification_unavailable"}
		var proof AuthFlow
		proofErr := applyAuthFlowMatch(DB, token, AuthFlowMatch{Purpose: deletedAccountEmailPurpose}).First(&proof).Error
		id, ok := ParseDeletedAccountCoordinate(proof.SessionId)
		if proofErr == nil && ok && proof.UserId > 0 {
			var review DeletedAccountCase
			if err := DB.First(&review, id).Error; err == nil && review.UserID == proof.UserId && review.Action == DeletedAccountReleaseEmail {
				audit.UserID, audit.CaseID, audit.DeletionVersion, audit.Action = review.UserID, review.ID, review.DeletionVersion, review.Action
			}
		}
	}
	if !DeletedAccountRecoveryEnabled() {
		return ErrDeletedAccountUnavailable
	}
	_, err := ConsumeAuthFlowWithAction(token, AuthFlowMatch{Purpose: deletedAccountEmailPurpose}, func(tx *gorm.DB, flow *AuthFlow) error {
		id, err := strconv.ParseInt(flow.SessionId, 10, 64)
		if err != nil || id <= 0 {
			return ErrDeletedAccountUnavailable
		}
		var review DeletedAccountCase
		if err := lockForUpdate(tx).First(&review, id).Error; err != nil {
			return err
		}
		now := time.Now().Unix()
		if review.UserID != flow.UserId || review.Action != DeletedAccountReleaseEmail || review.ClaimedAt == 0 || review.ConfirmedAt != 0 || review.CompletedAt != 0 || review.ExpiresAt <= now {
			return ErrDeletedAccountUnavailable
		}
		user, err := deletedAccountWithTx(tx, review.UserID, review.DeletionVersion, review.Action)
		if err != nil {
			return err
		}
		confirmedAt := time.Now()
		if user.EmailBindingVersion != review.EmailBindingVersion || review.ExpiresAt <= confirmedAt.Unix() || !flow.ExpiresAt.After(confirmedAt) {
			return ErrDeletedAccountUnavailable
		}
		if err := tx.Model(&review).Update("confirmed_at", confirmedAt.Unix()).Error; err != nil {
			return err
		}
		if audit != nil {
			*audit = DeletedAccountVerification{
				UserID: review.UserID, CaseID: review.ID, DeletionVersion: review.DeletionVersion,
				Action: review.Action, Method: "email", Code: "verified",
			}
		}
		return nil
	})
	if audit != nil && err != nil {
		audit.Code = "verification_unavailable"
		if errors.Is(err, ErrAuthFlowConsumed) {
			audit.Code = "proof_replayed"
		} else if errors.Is(err, ErrAuthFlowExpired) {
			audit.Code = "proof_expired"
		}
	}
	return err
}

func CompleteDeletedAccountCase(authorization AuthFlowAuthorization, userID int, version, caseID int64, action DeletedAccountAction, ticket string) error {
	if version <= 0 || caseID <= 0 || !action.Valid() || !ValidDeletedAccountTicket(ticket) ||
		authorization.ProofID <= 0 || authorization.Scope != "admin.user.deleted."+string(action) || authorization.ContextHash == "" {
		return ErrDeletedAccountUnavailable
	}
	var email string
	if action == DeletedAccountReleaseEmail {
		// Only use this unlocked read to obtain the lock key. The locked
		// target below must still have exactly this normalized address.
		var candidate User
		if err := DB.Unscoped().Select("email").First(&candidate, userID).Error; err != nil {
			return err
		}
		email = NormalizeEmail(candidate.Email)
		if email == "" {
			return ErrDeletedAccountUnavailable
		}
	}
	var nextAuthVersion int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		// Atomically claim the consent. This is also the first write on SQLite.
		now := time.Now().Unix()
		result := tx.Model(&DeletedAccountCase{}).
			Where("id = ? AND user_id = ? AND deletion_version = ? AND action = ? AND ticket = ? AND confirmed_at > 0 AND completed_at = 0 AND expires_at > ?",
				caseID, userID, version, action, ticket, now).
			Updates(map[string]any{"completed_at": now, "completed_by": authorization.UserID, "admin_proof_id": authorization.ProofID})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrDeletedAccountUnavailable
		}
		// Take the mailbox ownership lock before the first snapshot read;
		// MySQL REPEATABLE READ would otherwise miss commits made while waiting.
		if action == DeletedAccountReleaseEmail {
			if err := lockNormalizedEmail(tx, email); err != nil {
				return err
			}
		}
		if err := checkDeletedAccountOperator(tx, authorization.AuthSessionIdentity, userID); err != nil {
			return err
		}
		var review DeletedAccountCase
		if err := tx.First(&review, caseID).Error; err != nil {
			return err
		}
		if review.Ticket != ticket || review.ExpiresAt <= time.Now().Unix() {
			return ErrDeletedAccountUnavailable
		}
		user, err := deletedAccountWithTx(tx, userID, version, action)
		if err != nil {
			return err
		}
		if user.EmailBindingVersion != review.EmailBindingVersion || user.AuthVersion == math.MaxInt64 {
			return ErrDeletedAccountUnavailable
		}
		patch := map[string]any{"self_deletion_version": 0, "deleted_account_password_eligible": false}
		if action == DeletedAccountRestore {
			if user.RelayTokenEpoch == math.MaxInt64 {
				return ErrDeletedAccountUnavailable
			}
			patch["deleted_at"] = nil
			patch["relay_token_epoch"] = user.RelayTokenEpoch + 1
			patch["access_token"] = nil
			patch["access_token_created_at"] = nil
		} else {
			if NormalizeEmail(user.Email) != email || user.EmailBindingVersion == math.MaxInt64 {
				return ErrDeletedAccountUnavailable
			}
			if err := ensureEmailAvailableWithTx(tx, email, userID); err != nil {
				return err
			}
			patch["email"] = ""
			patch["email_binding_version"] = user.EmailBindingVersion + 1
		}
		if _, err := DeleteUserAccessTokensWithTx(tx, userID); err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", userID).Delete(&AuthFlow{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&UserSession{}).Where("user_id = ? AND status = ?", userID, UserSessionStatusActive).
			Updates(map[string]any{"status": UserSessionStatusRevoked, "revoked_at": now, "revoked_reason": "user_deleted"}).Error; err != nil {
			return err
		}
		// Recheck after the potentially blocking row locks and before publishing
		// a deny fence for the account mutation.
		if review.ExpiresAt <= time.Now().Unix() {
			return ErrDeletedAccountUnavailable
		}
		nextAuthVersion, err = IncrementUserAuthVersionWithTx(tx, userID)
		if err != nil {
			return err
		}
		result = tx.Unscoped().Model(&User{}).Where("id = ? AND deleted_at IS NOT NULL AND self_deletion_version = ?", userID, version).Updates(patch)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrDeletedAccountUnavailable
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The database has already committed. Never report a replayable failure to
	// the administrator just because refreshing the Redis projection failed.
	if err := publishCommittedUserAuthVersion(userID, nextAuthVersion); err != nil {
		common.SysError(common.LogText("failed to publish deleted-account authorization version for user %d", userID))
	}
	if err := invalidateUserCache(userID); err != nil {
		common.SysError(common.LogText("failed to invalidate deleted-account cache for user %d", userID))
	}
	return nil
}
