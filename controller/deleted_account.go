package controller

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type deletedAccountCaseRequest struct {
	Action          model.DeletedAccountAction `json:"action"`
	DeletionVersion string                     `json:"deletion_version"`
	Ticket          string                     `json:"ticket"`
	CaseID          string                     `json:"case_id"`
}

func deletedAccountUnavailable(c *gin.Context) {
	common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage(model.ErrDeletedAccountUnavailable.Error()))
}

func deletedAccountOperator(c *gin.Context) (service.AuthIdentity, int, bool) {
	setAuthNoStore(c)
	identity, browser := middleware.GetSessionAuthIdentity(c)
	id, err := strconv.Atoi(c.Param("id"))
	if !browser || err != nil || id <= 0 || !model.DeletedAccountRecoveryEnabled() {
		deletedAccountUnavailable(c)
		return service.AuthIdentity{}, 0, false
	}
	return identity, id, true
}

func GetDeletedAccountCases(c *gin.Context) {
	identity, userID, ok := deletedAccountOperator(c)
	if !ok {
		return
	}
	version, cases, err := model.GetDeletedAccountCases(identity, userID)
	if err != nil {
		deletedAccountUnavailable(c)
		return
	}
	items := make([]gin.H, 0, len(cases))
	for _, review := range cases {
		items = append(items, gin.H{
			"id": strconv.FormatInt(review.ID, 10), "action": review.Action,
			"ticket": review.Ticket, "expires_at": review.ExpiresAt, "confirmed": review.ConfirmedAt > 0,
		})
	}
	common.ApiSuccess(c, gin.H{"deletion_version": strconv.FormatInt(version, 10), "cases": items})
}

func OpenDeletedAccountCase(c *gin.Context) {
	identity, userID, ok := deletedAccountOperator(c)
	if !ok {
		return
	}
	var req deletedAccountCaseRequest
	if err := common.DecodeJson(c.Request.Body, &req); err != nil || req.CaseID != "" {
		deletedAccountUnavailable(c)
		return
	}
	version, ok := model.ParseDeletedAccountCoordinate(req.DeletionVersion)
	if !ok {
		deletedAccountUnavailable(c)
		return
	}
	review, token, err := model.OpenDeletedAccountCase(identity, userID, version, req.Action, req.Ticket)
	if err != nil {
		deletedAccountUnavailable(c)
		return
	}
	recordManageAuditFor(c, userID, "user.deleted_account_case_opened", map[string]any{
		"case_id": review.ID, "deletion_version": version, "action": review.Action, "ticket": review.Ticket,
	})
	common.ApiSuccess(c, gin.H{"token": token})
}

func CompleteDeletedAccountCase(c *gin.Context) {
	_, userID, ok := deletedAccountOperator(c)
	if !ok {
		return
	}
	var req deletedAccountCaseRequest
	if err := common.DecodeJson(c.Request.Body, &req); err != nil || !req.Action.Valid() || !model.ValidDeletedAccountTicket(req.Ticket) {
		deletedAccountUnavailable(c)
		return
	}
	version, versionOK := model.ParseDeletedAccountCoordinate(req.DeletionVersion)
	caseID, caseOK := model.ParseDeletedAccountCoordinate(req.CaseID)
	if !versionOK || !caseOK {
		deletedAccountUnavailable(c)
		return
	}
	scope := service.VerificationScopeDeletedUserRestore
	if req.Action == model.DeletedAccountReleaseEmail {
		scope = service.VerificationScopeDeletedUserEmail
	}
	proof := requireAdminUserProof(c, scope, service.DeletedUserContext{
		UserID: userID, DeletionVersion: req.DeletionVersion, Ticket: req.Ticket, CaseID: req.CaseID,
	})
	if proof == nil {
		return
	}
	if err := model.CompleteDeletedAccountCase(*proof, userID, version, caseID, req.Action, req.Ticket); err != nil {
		deletedAccountUnavailable(c)
		return
	}
	recordManageAuditFor(c, userID, "user.deleted_account_case_completed", map[string]any{
		"case_id": caseID, "deletion_version": version, "action": req.Action, "ticket": req.Ticket,
	})
	common.ApiSuccess(c, nil)
}

func ConfirmDeletedAccount(c *gin.Context) {
	setAuthNoStore(c)
	var req struct {
		Token             string                     `json:"token"`
		Action            model.DeletedAccountAction `json:"action"`
		Consent           bool                       `json:"consent"`
		Password          string                     `json:"password"`
		PasswordEncrypted string                     `json:"password_encrypted"`
		EncryptionKeyID   string                     `json:"encryption_key_id"`
		TOTPCode          string                     `json:"totp_code"`
	}
	if !model.DeletedAccountRecoveryEnabled() || common.DecodeJson(c.Request.Body, &req) != nil || !req.Consent || !validDeletedAccountToken(req.Token) {
		deletedAccountUnavailable(c)
		recordUserSecurityAudit(c, 0, "user.deleted_account_authentication", map[string]any{
			"method": "password", "code": "rejected_request", "success": false,
		})
		return
	}
	password := req.Password
	if common.PasswordLoginEncryptionEnabled {
		var err error
		password, err = common.DecryptPassword(req.PasswordEncrypted, req.EncryptionKeyID)
		if err != nil {
			deletedAccountUnavailable(c)
			recordUserSecurityAudit(c, 0, "user.deleted_account_authentication", map[string]any{
				"method": "password", "code": "invalid_encrypted_password", "success": false,
			})
			return
		}
	}
	var verified model.DeletedAccountVerification
	email, token, err := model.ConfirmDeletedAccountWithAudit(req.Token, req.Action, password, req.TOTPCode, &verified)
	if err != nil {
		deletedAccountUnavailable(c)
		var failure *model.DeletedAccountAuthenticationError
		if errors.As(err, &failure) {
			recordUserSecurityAudit(c, failure.UserID, "user.deleted_account_authentication", map[string]any{
				"case_id": failure.CaseID, "deletion_version": failure.DeletionVersion,
				"action": failure.Action, "attempts": failure.Attempts, "method": failure.Method,
				"code": failure.Code, "success": false,
			})
		} else {
			// Unknown, expired and consumed invitations have no trusted owner.
			// Do not attribute attacker-supplied coordinates or log error details.
			recordUserSecurityAudit(c, 0, "user.deleted_account_authentication", map[string]any{
				"method": "password", "code": "verification_unavailable", "success": false,
			})
		}
		return
	}
	// This records the committed authentication decision, not email delivery.
	// Preserve it even if a subsequent send fails and its claim is rolled back.
	recordUserSecurityAudit(c, verified.UserID, "user.deleted_account_authentication", map[string]any{
		"case_id": verified.CaseID, "deletion_version": verified.DeletionVersion,
		"action": verified.Action, "attempts": verified.Attempts, "method": verified.Method,
		"code": verified.Code, "success": true,
	})
	if token != "" {
		subject := i18n.T(c, i18n.MsgEmailDeletedAccountReleaseSubject, map[string]any{"SystemName": common.SystemName})
		content := fmt.Sprintf("<p>%s</p><p>%s</p>",
			i18n.T(c, i18n.MsgEmailVerificationCode, map[string]any{"Code": token}),
			i18n.T(c, i18n.MsgEmailDeletedAccountReleaseAdvice))
		if err := service.SendEmailWithContext(c.Request.Context(), i18n.StatedLang(c), subject, email, content); err != nil {
			// A rejected or timed-out send must not strand a claimed case. A late
			// delivery is harmless because its proof is invalidated before retry.
			// Do not log errors that may contain the mailbox or usable tokens.
			if err := model.CancelDeletedAccountEmailDelivery(req.Token, token); err != nil {
				common.SysError(common.LogText("failed to cancel deleted-account email delivery"))
			}
			deletedAccountUnavailable(c)
			return
		}
	}
	common.ApiSuccess(c, gin.H{"email_required": token != ""})
}

func ConfirmDeletedAccountEmail(c *gin.Context) {
	setAuthNoStore(c)
	var req struct {
		Token string `json:"token"`
	}
	if !model.DeletedAccountRecoveryEnabled() || common.DecodeJson(c.Request.Body, &req) != nil || !validDeletedAccountToken(req.Token) {
		deletedAccountUnavailable(c)
		recordUserSecurityAudit(c, 0, "user.deleted_account_email_verification", map[string]any{
			"method": "email", "code": "rejected_request", "success": false,
		})
		return
	}
	var verified model.DeletedAccountVerification
	err := model.ConfirmDeletedAccountEmailWithAudit(req.Token, &verified)
	params := map[string]any{"method": "email", "code": verified.Code, "success": err == nil}
	if verified.UserID > 0 {
		params["case_id"], params["deletion_version"], params["action"] = verified.CaseID, verified.DeletionVersion, verified.Action
	}
	if err != nil {
		deletedAccountUnavailable(c)
	} else {
		common.ApiSuccess(c, nil)
	}
	recordUserSecurityAudit(c, verified.UserID, "user.deleted_account_email_verification", params)
}

func validDeletedAccountToken(value string) bool {
	encoding := base64.RawURLEncoding.Strict()
	if len(value) != encoding.EncodedLen(model.AuthFlowTokenBytes) {
		return false
	}
	raw, err := encoding.DecodeString(value)
	return err == nil && len(raw) == model.AuthFlowTokenBytes && encoding.EncodeToString(raw) == value
}
