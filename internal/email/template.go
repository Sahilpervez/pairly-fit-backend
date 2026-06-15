package email

import (
	"strings"
	"text/template"
)

// otpData is the view model for the OTP email templates.
type otpData struct {
	Code string
}

// otpHTMLTemplate is parsed once at startup. We use text/template (not
// html/template) on purpose: the OTP code is a server-generated numeric string
// (no injection surface), and html/template would strip the HTML comments that
// carry the Outlook (`<!--[if mso]>`) conditionals and the inbox preheader.
var otpHTMLTemplate = template.Must(template.New("otp_html").Parse(otpHTMLSource))

// RenderOTPHTML renders the responsive HTML body for an OTP email.
func RenderOTPHTML(code string) (string, error) {
	var b strings.Builder
	if err := otpHTMLTemplate.Execute(&b, otpData{Code: code}); err != nil {
		return "", err
	}
	return b.String(), nil
}

// RenderOTPText renders the plain-text fallback body for an OTP email. Every
// HTML email ships with a text/plain alternative for clients that don't render
// HTML and for spam-filter friendliness.
func RenderOTPText(code string) string {
	return strings.Join([]string{
		"Pairly Fit",
		"",
		"Verify your email",
		"",
		"Use this verification code to finish signing in to your Pairly Fit account:",
		"",
		"    " + code,
		"",
		"This code expires in a few minutes. For your security, don't share it with anyone.",
		"",
		"Didn't try to sign in? You can safely ignore this email -- your account is still secure.",
		"",
		"(c) 2026 Pairly Fit",
	}, "\r\n")
}

// otpHTMLSource is a table-based, inline-styled, ~600px responsive email.
// Layout uses tables (not flex/grid) and inline CSS for broad email-client
// support (Outlook in particular); the <style> block holds progressive
// enhancements (mobile + dark mode) that capable clients pick up.
const otpHTMLSource = `<!DOCTYPE html>
<html lang="en" xmlns="http://www.w3.org/1999/xhtml">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <meta http-equiv="X-UA-Compatible" content="IE=edge">
  <meta name="color-scheme" content="light dark">
  <meta name="supported-color-schemes" content="light dark">
  <title>Your verification code</title>
  <!--[if mso]>
  <noscript><xml><o:OfficeDocumentSettings><o:PixelsPerInch>96</o:PixelsPerInch></o:OfficeDocumentSettings></xml></noscript>
  <![endif]-->
  <style>
    @media only screen and (max-width:600px){
      .container{width:100% !important;}
      .px{padding-left:24px !important;padding-right:24px !important;}
      .code{font-size:34px !important;letter-spacing:8px !important;}
    }
    @media (prefers-color-scheme: dark){
      .bg{background:#0b0f17 !important;}
      .card{background:#151b26 !important;}
      .heading{color:#f2f4f8 !important;}
      .body-text{color:#aab3c0 !important;}
      .muted{color:#8b95a4 !important;}
      .codebox{background:#1b2434 !important;border-color:#2b3648 !important;}
      .divider{border-color:#2b3648 !important;}
    }
  </style>
</head>
<body class="bg" style="margin:0;padding:0;background:#f4f5f7;-webkit-font-smoothing:antialiased;">
  <div style="display:none;max-height:0;overflow:hidden;opacity:0;mso-hide:all;">Your Pairly Fit verification code is {{.Code}}. It expires in a few minutes.</div>
  <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background:#f4f5f7;">
    <tr>
      <td align="center" style="padding:32px 16px;">
        <table role="presentation" class="container" width="600" cellpadding="0" cellspacing="0" border="0" style="width:600px;max-width:600px;">
          <tr>
            <td style="padding:0 0 24px 0;text-align:center;">
              <span style="font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:22px;font-weight:700;color:#4f46e5;letter-spacing:0.3px;">Pairly&nbsp;Fit</span>
            </td>
          </tr>
          <tr>
            <td class="card" style="background:#ffffff;border-radius:16px;box-shadow:0 1px 3px rgba(16,24,40,0.08);overflow:hidden;">
              <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                <tr><td style="height:6px;line-height:6px;font-size:0;background:#4f46e5;background:linear-gradient(90deg,#4f46e5,#7c3aed);">&nbsp;</td></tr>
              </table>
              <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                <tr>
                  <td class="px" style="padding:40px 48px 0 48px;">
                    <h1 class="heading" style="margin:0;font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:24px;line-height:1.3;font-weight:700;color:#101828;">Verify your email</h1>
                  </td>
                </tr>
                <tr>
                  <td class="px" style="padding:10px 48px 0 48px;">
                    <p class="body-text" style="margin:0;font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:15px;line-height:1.6;color:#475467;">Use the verification code below to finish signing in to your Pairly Fit account.</p>
                  </td>
                </tr>
                <tr>
                  <td class="px" style="padding:28px 48px 0 48px;">
                    <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                      <tr>
                        <td class="codebox" align="center" style="background:#f5f6ff;border:1px solid #e4e7ff;border-radius:12px;padding:22px 16px;">
                          <span class="code" style="font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:42px;font-weight:700;letter-spacing:12px;color:#4f46e5;">{{.Code}}</span>
                        </td>
                      </tr>
                    </table>
                  </td>
                </tr>
                <tr>
                  <td class="px" style="padding:18px 48px 0 48px;">
                    <p class="muted" style="margin:0;font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:14px;line-height:1.6;color:#667085;">This code expires in <strong style="color:#475467;">a few minutes</strong>. For your security, don't share it with anyone.</p>
                  </td>
                </tr>
                <tr>
                  <td class="px" style="padding:24px 48px 40px 48px;">
                    <hr class="divider" style="border:none;border-top:1px solid #eaecf0;margin:0 0 20px 0;">
                    <p class="muted" style="margin:0;font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:13px;line-height:1.6;color:#98a2b3;">Didn't try to sign in? You can safely ignore this email &mdash; your account is still secure.</p>
                  </td>
                </tr>
              </table>
            </td>
          </tr>
          <tr>
            <td style="padding:24px 16px;text-align:center;">
              <p style="margin:0;font-family:'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:12px;line-height:1.5;color:#98a2b3;">&copy; 2026 Pairly Fit. All rights reserved.</p>
            </td>
          </tr>
        </table>
      </td>
    </tr>
  </table>
</body>
</html>`
