package common

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"html"
	"net"
	"net/smtp"
	"strings"
	"time"
)

func generateMessageID(from string) (string, error) {
	_, domain, ok := strings.Cut(from, "@")
	if !ok {
		return "", fmt.Errorf("invalid SMTP account")
	}
	return fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), GetRandomString(12), domain), nil
}

// A delivery must use the same server, TLS policy and credentials throughout,
// even if the administrator edits the mail settings during the handshake.
type smtpSettings struct {
	server             string
	port               int
	from               string
	username           string
	password           string
	implicitTLS        bool
	startTLS           bool
	insecureSkipVerify bool
	forceLogin         bool
}

func smtpSettingsSnapshot() smtpSettings {
	OptionMapRWMutex.RLock()
	defer OptionMapRWMutex.RUnlock()
	return smtpSettings{
		server:             SMTPServer,
		port:               SMTPPort,
		from:               SMTPFrom,
		username:           SMTPAccount,
		password:           SMTPToken,
		implicitTLS:        SMTPSSLEnabled || (SMTPPort == 465 && !SMTPStartTLSEnabled),
		startTLS:           SMTPStartTLSEnabled,
		insecureSkipVerify: SMTPInsecureSkipVerify,
		forceLogin:         SMTPForceAuthLogin,
	}
}

func (s smtpSettings) newClient(addr string) (*smtp.Client, error) {
	// Bound the whole exchange, including the greeting, TLS handshake and DATA.
	deadline := time.Now().Add(20 * time.Second)
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	config := &tls.Config{
		ServerName:         s.server,
		InsecureSkipVerify: s.insecureSkipVerify, // #nosec G402 -- admin-controlled SMTP compatibility option.
	}
	if s.implicitTLS {
		conn = tls.Client(conn, config)
	}
	client, err := smtp.NewClient(conn, s.server)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if s.startTLS && !s.implicitTLS {
		if supported, _ := client.Extension("STARTTLS"); !supported {
			_ = client.Close()
			return nil, fmt.Errorf("SMTP server does not support STARTTLS")
		}
		if err := client.StartTLS(config); err != nil {
			_ = client.Close()
			return nil, err
		}
	}
	return client, nil
}

func getSMTPAuth() smtp.Auth {
	return AutoSMTPAuth(SMTPAccount, SMTPToken)
}

func shouldAuthenticateSMTP() bool {
	return SMTPAccount != "" && SMTPToken != ""
}

func smtpTLSConfig() *tls.Config {
	return &tls.Config{
		ServerName:         SMTPServer,
		InsecureSkipVerify: SMTPInsecureSkipVerify, // #nosec G402 -- admin-controlled SMTP compatibility option.
	}
}

const emailDeliveryTimeout = 20 * time.Second

// smtpContextConn keeps cancellation active for the entire SMTP conversation,
// including the greeting, STARTTLS, AUTH, DATA and QUIT. Closing the client
// releases both the cancellation callback and the delivery timer.
type smtpContextConn struct {
	net.Conn
	cancel     context.CancelFunc
	stopCancel func() bool
}

func (conn *smtpContextConn) Close() error {
	conn.stopCancel()
	err := conn.Conn.Close()
	conn.cancel()
	return err
}

func newSMTPClient(addr string) (*smtp.Client, error) {
	return newSMTPClientWithContext(context.Background(), addr)
}

func newSMTPClientWithContext(ctx context.Context, addr string) (*smtp.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, emailDeliveryTimeout)
	rawConn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		cancel()
		return nil, err
	}
	conn := &smtpContextConn{Conn: rawConn, cancel: cancel}
	conn.stopCancel = context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	// One absolute deadline bounds both reads and writes, including TLS I/O.
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var transport net.Conn = conn
	implicitTLS := SMTPSSLEnabled || (SMTPPort == 465 && !SMTPStartTLSEnabled)
	if implicitTLS {
		tlsConn := tls.Client(conn, smtpTLSConfig())
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		transport = tlsConn
	}
	client, err := smtp.NewClient(transport, SMTPServer)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !implicitTLS && SMTPStartTLSEnabled {
		startTLSSupported, _ := client.Extension("STARTTLS")
		if !startTLSSupported {
			_ = client.Close()
			return nil, fmt.Errorf("SMTP server does not support STARTTLS")
		}
		if err := client.StartTLS(smtpTLSConfig()); err != nil {
			_ = client.Close()
			return nil, err
		}
	}
	return client, nil
}

func wrapEmailTemplate(body, lang, footer string) string {
	logo := ""
	if SystemName != "" {
		logo = string([]rune(SystemName)[0])
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="%s">
<head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0"></head>
<body style="margin:0;padding:0;background-color:#eef2f7;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'Helvetica Neue',Arial,sans-serif;-webkit-font-smoothing:antialiased;">
<table width="100%%" cellpadding="0" cellspacing="0" role="presentation" style="background-color:#eef2f7;">
<tr><td align="center" style="padding:40px 16px 48px;">
  <table width="600" cellpadding="0" cellspacing="0" role="presentation" style="max-width:600px;width:100%%;">
    <!-- Header -->
    <tr><td style="background:linear-gradient(135deg,#4f46e5 0%%,#7c3aed 50%%,#a855f7 100%%);border-radius:16px 16px 0 0;padding:36px 44px;text-align:center;">
      <table width="100%%" cellpadding="0" cellspacing="0" role="presentation">
        <tr><td align="center">
          <div style="width:48px;height:48px;background:rgba(255,255,255,0.2);border-radius:12px;display:inline-block;line-height:48px;font-size:22px;color:#ffffff;font-weight:bold;">%s</div>
        </td></tr>
        <tr><td align="center" style="padding-top:14px;">
          <span style="font-size:22px;font-weight:700;color:#ffffff;letter-spacing:0.5px;">%s</span>
        </td></tr>
      </table>
    </td></tr>
    <!-- Body -->
    <tr><td style="background:#ffffff;padding:40px 44px;color:#1e293b;font-size:15px;line-height:1.8;">
      %s
    </td></tr>
    <!-- Footer -->
    <tr><td style="background:#f8fafc;border-radius:0 0 16px 16px;padding:24px 44px;border-top:1px solid #f1f5f9;">
      <table width="100%%" cellpadding="0" cellspacing="0" role="presentation">
        <tr><td align="center" style="color:#94a3b8;font-size:12px;line-height:1.6;">
          %s
        </td></tr>
      </table>
    </td></tr>
  </table>
</td></tr>
</table>
</body>
</html>`, html.EscapeString(lang), html.EscapeString(logo), html.EscapeString(SystemName), body, html.EscapeString(footer))
}

func SendEmail(subject string, receiver string, content string) error {
	return SendEmailWithContext(context.Background(), subject, receiver, content)
}

// SendEmailWithContext bounds delivery to 20 seconds or the caller's earlier
// deadline and interrupts active network I/O when the caller cancels.
func SendEmailWithContext(ctx context.Context, subject, receiver, content string) error {
	return sendEmail(ctx, subject, receiver, content, false)
}

// SendEmailWithTemplate sends the supplied body in the site's styled HTML
// template. The caller supplies the recipient's resolved language and footer.
func SendEmailWithTemplate(subject, receiver, content, lang, footer string) error {
	return SendEmailWithTemplateContext(context.Background(), subject, receiver, content, lang, footer)
}

// SendEmailWithTemplateContext is the context-aware version of SendEmailWithTemplate.
func SendEmailWithTemplateContext(ctx context.Context, subject, receiver, content, lang, footer string) error {
	return sendEmail(ctx, subject, receiver, wrapEmailTemplate(content, lang, footer), true)
}

func sendEmail(ctx context.Context, subject, receiver, content string, templated bool) (err error) {
	ctx, cancel := context.WithTimeout(ctx, emailDeliveryTimeout)
	defer cancel()
	defer func() {
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			// A socket deadline may fire just before the context timer does.
			err = context.DeadlineExceeded
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	OptionMapRWMutex.RLock()
	provider := OptionMap["EmailProvider"]
	resendKey := OptionMap["ResendApiKey"]
	resendFrom := OptionMap["ResendFrom"]
	OptionMapRWMutex.RUnlock()
	// One selector controls delivery. Never fall back to a second provider:
	// a failed response does not prove that the first provider did not send.
	switch provider {
	case "resend":
		return sendResendEmailWithContext(ctx, resendKey, resendFrom, subject, receiver, content)
	case "", "smtp": // Preserve existing installations without a selector.
	default:
		return NewMessage("Email sending method must be SMTP or Resend")
	}
	// The fallback sender stays request-local: concurrent deliveries must not
	// write the fallback back into the shared global settings.
	from := SMTPFrom
	if from == "" { // for compatibility
		from = SMTPAccount
	}
	id, err2 := generateMessageID(from)
	if err2 != nil {
		return err2
	}
	if SMTPServer == "" && SMTPAccount == "" {
		return NewMessage("SMTP server is not configured")
	}
	if !templated {
		content = wrapEmailTemplate(content, "zh", fmt.Sprintf("此邮件由 %s 系统自动发送，请勿直接回复", SystemName))
	}
	encodedSubject := fmt.Sprintf("=?UTF-8?B?%s?=", base64.StdEncoding.EncodeToString([]byte(subject)))
	mail := []byte(fmt.Sprintf("To: %s\r\n"+
		"From: %s <%s>\r\n"+
		"Subject: %s\r\n"+
		"Date: %s\r\n"+
		"Message-ID: %s\r\n"+
		"Content-Type: text/html; charset=UTF-8\r\n\r\n%s\r\n",
		receiver, SystemName, from, encodedSubject, time.Now().Format(time.RFC1123Z), id, content))
	auth := getSMTPAuth()
	addr := fmt.Sprintf("%s:%d", SMTPServer, SMTPPort)
	to := strings.Split(receiver, ";")
	client, err := newSMTPClientWithContext(ctx, addr)
	if err != nil {
		return err
	}
	defer client.Close()
	if shouldAuthenticateSMTP() {
		if err = client.Auth(auth); err != nil {
			return err
		}
	}
	if err = client.Mail(from); err != nil {
		return err
	}
	for _, receiver := range to {
		if err = client.Rcpt(receiver); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	_, err = w.Write(mail)
	if err != nil {
		return err
	}
	err = w.Close()
	if err != nil {
		return err
	}
	err = client.Quit()
	if err != nil {
		// SMTP replies can echo recipients, credentials or message content.
		SysError(LogText("SMTP email delivery failed"))
	}
	return err
}
