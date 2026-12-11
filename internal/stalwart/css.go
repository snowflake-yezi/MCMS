package stalwart

import (
	"regexp"
	"strings"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

var unsafeCSS = regexp.MustCompile(`(?i)[\\<\x00-\x08\x0b\x0e-\x1f]|@(?:import|charset)|expression\s*\(|(?:javascript|vbscript|behavior)\s*:|-moz-binding|data\s*:\s*(?:text/html|image/svg)`)
var bracketedCSSCID = regexp.MustCompile(`(?i)(url\(\s*["']?cid:)<([a-z0-9._%+@-]+)>(["']?\s*\))`)
var cssProperty = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`)

// Serialize complete CSS rules and declarations. Only media queries and font
// faces need at-rule blocks in mail. Drop imports, escapes and custom properties.
func safeCSS(raw string, inline bool) string {
	// A few senders copy MIME's angle brackets into the CSS URL.
	if strings.Contains(raw, "<") {
		raw = bracketedCSSCID.ReplaceAllString(raw, "${1}${2}${3}")
	}
	p := css.NewParser(parse.NewInputString(raw), inline)
	var out strings.Builder
	skip := 0
	for {
		grammar, _, data := p.Next()
		if grammar == css.ErrorGrammar {
			if !p.HasParseError() {
				break
			}
			continue
		}
		switch grammar {
		case css.EndRulesetGrammar, css.EndAtRuleGrammar:
			if skip > 0 {
				skip--
			} else {
				out.WriteByte('}')
			}
			continue
		}
		block := grammar == css.BeginRulesetGrammar || grammar == css.BeginAtRuleGrammar
		if skip > 0 {
			if block {
				skip++
			}
			continue
		}
		if !block && grammar != css.DeclarationGrammar {
			continue
		}
		var tokens strings.Builder
		for _, t := range p.Values() {
			tokens.Write(t.Data)
		}
		value := tokens.String()
		name := string(data)
		unsafe := unsafeCSS.MatchString(value) || strings.ContainsAny(value, "{}")
		if block {
			if inline || unsafe || grammar == css.BeginAtRuleGrammar && name != "@media" && name != "@font-face" {
				skip++
				continue
			}
			if grammar == css.BeginAtRuleGrammar {
				out.WriteString(name + " ")
			}
			out.WriteString(value + "{")
			continue
		}
		if unsafe || !cssProperty.MatchString(name) || strings.EqualFold(name, "behavior") {
			continue
		}
		if strings.EqualFold(name, "position") {
			switch strings.ToLower(strings.TrimSpace(strings.SplitN(value, "!", 2)[0])) {
			case "static", "relative", "absolute", "sticky":
			default:
				value = "static"
			}
		}
		out.WriteString(name + ":" + value + ";")
	}
	return out.String()
}
