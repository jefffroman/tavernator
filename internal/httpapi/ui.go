package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// handleRoot serves the hanging tavern sign: one generated name, and the
// running version stated loudly enough that nobody has to go looking for it.
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, renderBanner(s.gen.Name(), s.health()))
}

const signIndent = "      "

func renderBanner(name string, h Health) string {
	var b strings.Builder

	b.WriteString("\n")
	for _, line := range signBox(strings.ToUpper(name)) {
		b.WriteString(signIndent)
		b.WriteString(line)
		b.WriteString("\n")
	}

	rule := strings.Repeat("═", 46)
	fmt.Fprintf(&b, "\n  %s\n", rule)
	fmt.Fprintf(&b, "   TAVERNATOR %s\n", strings.ToUpper(h.Code))
	fmt.Fprintf(&b, "  %s\n\n", rule)

	if h.Dev {
		b.WriteString("   ⚠  development build — self-update is disabled\n\n")
	}

	fmt.Fprintf(&b, "   platform     %s\n", h.Platform)
	fmt.Fprintf(&b, "   commit       %s\n", h.ShortCommit())
	fmt.Fprintf(&b, "   built        %s\n", h.BuildTime)
	fmt.Fprintf(&b, "   word lists   %s  (%d possible signs)\n", h.DataVersion, h.Combinations)
	fmt.Fprintf(&b, "   uptime       %s\n", time.Duration(h.UptimeSec)*time.Second)
	fmt.Fprintf(&b, "   pid          %d\n\n", h.PID)

	b.WriteString("   GET /name      one tavern name, as JSON\n")
	b.WriteString("   GET /health    full diagnostics, as JSON\n")
	b.WriteString("   GET /healthz   liveness probe\n\n")

	return b.String()
}

// signBox frames text in a hanging-sign border, padded to a minimum width so
// short names still look like a sign rather than a label.
func signBox(text string) []string {
	const minInner = 34

	width := utf8.RuneCountInString(text)
	inner := max(width+8, minInner)

	pad := inner - width
	left := pad / 2
	right := pad - left

	bar := strings.Repeat("═", inner)
	return []string{
		"╔" + bar + "╗",
		"║" + strings.Repeat(" ", left) + text + strings.Repeat(" ", right) + "║",
		"╚" + bar + "╝",
	}
}
