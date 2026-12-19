package sanitize

import "regexp"

var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----|$)`),
	regexp.MustCompile(`(?i)\bsk-[a-z0-9_-]+`),
	regexp.MustCompile(`(?i)\bbearer[ \t]+[a-z0-9._~+/=-]+`),
	// Match complete and unterminated quoted values, including nested JSON.
	regexp.MustCompile(`(?i)\b(?:[a-z0-9]+[_-])*(?:password|passwd|pwd|secret|private[_ -]?key|api[_ -]?key|access[_ -]?token|token)(?:\\?["'])?\s*[:=]\s*(?:\\"(?:[^"\r\n])*|"(?s:\\.|[^"\\])*(?:"|$)|'(?s:\\.|[^'\\])*(?:'|$)|[^\s,;}]+)`),
	regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`),
}

var orphanPEM = regexp.MustCompile(`(?is)^.*?-----END [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----`)

var pemFragment = regexp.MustCompile(`(?im)^[ \t]*(?:[a-z0-9+/]{40,}={0,2}|-----END [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----)[ \t]*\r?$`)

func Text(text string) string {
	for _, secret := range secrets {
		text = secret.ReplaceAllString(text, "[REDACTED]")
	}
	return text
}

func Logs(text string) string {
	// A tail can start inside a PEM block, after the BEGIN marker.
	text = orphanPEM.ReplaceAllString(Text(text), "[REDACTED]")
	return pemFragment.ReplaceAllString(text, "[REDACTED]")
}
