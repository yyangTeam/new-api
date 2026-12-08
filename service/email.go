package service

import (
	"context"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
)

// SendEmail sends recipient-facing mail with the site's styled template and
// the same language used for its subject and body.
func SendEmail(lang, subject, receiver, content string) error {
	return SendEmailWithContext(context.Background(), lang, subject, receiver, content)
}

// SendEmailWithContext preserves the localized template while bounding delivery
// to 20 seconds or the caller's earlier deadline and honoring cancellation.
func SendEmailWithContext(ctx context.Context, lang, subject, receiver, content string) error {
	lang = i18n.ResolveLanguage(lang)
	footer := i18n.Translate(lang, i18n.MsgEmailFooter, map[string]any{"SystemName": common.SystemName})
	return common.SendEmailWithTemplateContext(ctx, subject, receiver, content, lang, footer)
}
