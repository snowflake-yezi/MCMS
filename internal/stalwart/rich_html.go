package stalwart

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	node "golang.org/x/net/html"
)

func names(s string) map[string]bool {
	m := map[string]bool{}
	for _, name := range strings.Fields(s) {
		m[name] = true
	}
	return m
}

var allowedTags = names(`div span p br hr center section article header footer main aside nav h1 h2 h3 h4 h5 h6 blockquote pre code ul ol li dl dt dd figure figcaption address small big strong b em i u s strike del ins sub sup mark font abbr cite q bdi bdo wbr details summary table thead tbody tfoot tr td th caption colgroup col a img picture source`)
var blockedTags = names(`script noscript iframe frame frameset object embed applet base meta link title form input button select option textarea svg math canvas audio video template portal`)
var voidTags = names(`br hr img col wbr source`)
var layoutAttrs = names(`class id dir lang title alt role aria-label align valign width height bgcolor color border cellpadding cellspacing colspan rowspan headers scope span size face start media`)
var mediaQuery = regexp.MustCompile(`^[A-Za-z0-9 ():,./-]{1,256}$`)
var bodyColor = regexp.MustCompile(`^(?:#[0-9a-fA-F]{3}|#[0-9a-fA-F]{6}|[A-Za-z]+)$`)
var bodyAttrs = names(`class id dir lang bgcolor background style`)
var rasterData = regexp.MustCompile(`(?i)^data:image/(?:png|jpe?g|gif|webp|bmp|avif);base64,[a-z0-9+/]+={0,2}$`)
var descriptor = regexp.MustCompile(`^(?:[1-9][0-9]*w|(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)x)$`)

func allowedURL(raw string, image bool) bool {
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 || strings.Contains(raw, `\`) {
		return false
	}
	lower := strings.ToLower(raw)
	if image && strings.HasPrefix(lower, "data:") {
		return rasterData.MatchString(raw)
	}
	if image && strings.HasPrefix(lower, "cid:") {
		return len(raw) > 4
	}
	if !image && strings.HasPrefix(raw, "#") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if (u.Scheme == "http" || u.Scheme == "https" || image && strings.HasPrefix(raw, "//")) && u.Host != "" {
		return true
	}
	return !image && (u.Scheme == "mailto" || u.Scheme == "tel")
}
func safeSrcset(raw string) string {
	var valid []string
	for raw != "" {
		raw = strings.TrimLeft(raw, " ,\t\n\f\r")
		if raw == "" {
			break
		}
		start := 0
		// The first comma of a data URL separates its media type from its data.
		if strings.HasPrefix(strings.ToLower(raw[:min(5, len(raw))]), "data:") {
			if i := strings.IndexByte(raw, ','); i >= 0 {
				start = i + 1
			}
		}
		i := strings.IndexByte(raw[start:], ',')
		candidate := raw
		if i < 0 {
			raw = ""
		} else {
			candidate = raw[:start+i]
			raw = raw[start+i+1:]
		}
		fields := strings.Fields(candidate)
		if len(fields) > 0 && len(fields) <= 2 && allowedURL(fields[0], true) && (len(fields) == 1 || descriptor.MatchString(fields[1])) {
			valid = append(valid, strings.Join(fields, " "))
		}
	}
	return strings.Join(valid, ", ")
}
func richHTML(doc *node.Node) string {
	var styles, body strings.Builder
	var walk func(*node.Node, bool)
	walk = func(n *node.Node, head bool) {
		if n.Type == node.TextNode {
			if !head {
				body.WriteString(html.EscapeString(n.Data))
			}
			return
		}
		tag := n.Data
		if n.Namespace != "" || blockedTags[tag] {
			return
		}
		if n.Type == node.ElementNode && tag == "style" {
			if n.FirstChild != nil {
				if clean := safeCSS(n.FirstChild.Data, false); clean != "" {
					media := ""
					for _, a := range n.Attr {
						if a.Key == "media" {
							if !mediaQuery.MatchString(a.Val) || strings.TrimSpace(a.Val) == "" {
								return
							}
							media = ` media="` + a.Val + `"`
							break
						}
					}
					styles.WriteString("<style" + media + ">" + clean + "</style>")
				}
			}
			return
		}
		head = head || tag == "head"
		emit := n.Type == node.ElementNode && !head && allowedTags[tag]
		if tag == "body" && !head {
			if attrs := bodyWrapperAttrs(n.Attr); attrs != "" {
				tag, emit = "div", true
				body.WriteString(`<div data-mcms-body="1"` + attrs + `>`)
			}
		} else if emit {
			body.WriteString("<" + tag)
			writeAttrs(&body, tag, n.Attr)
			body.WriteByte('>')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, head)
		}
		if emit && !voidTags[tag] {
			body.WriteString("</" + tag + ">")
		}
	}
	walk(doc, false)
	return strings.TrimSpace(styles.String() + body.String())
}
func bodyWrapperAttrs(attrs []node.Attribute) string {
	var allowed []node.Attribute
	var color, background, style string
	for _, a := range attrs {
		if a.Namespace != "" || !bodyAttrs[a.Key] {
			continue
		}
		v := strings.TrimSpace(a.Val)
		switch a.Key {
		case "bgcolor":
			if !bodyColor.MatchString(v) {
				continue
			}
			color = "background-color:" + v + ";"
		case "background":
			if !allowedURL(v, true) || strings.ContainsAny(v, `"'<>`) {
				continue
			}
			background = `background-image:url("` + v + `");`
		case "style":
			style = v
			continue
		}
		allowed = append(allowed, a)
	}
	// Presentation hints have lower priority than the author's inline declarations.
	allowed = append(allowed, node.Attribute{Key: "style", Val: color + background + style})
	var out strings.Builder
	writeAttrs(&out, "div", allowed)
	return out.String()
}

func writeAttrs(out *strings.Builder, tag string, attrs []node.Attribute) {
	seen := map[string]bool{}
	for _, a := range attrs {
		k, v := a.Key, strings.TrimSpace(a.Val)
		if seen[k] || a.Namespace != "" {
			continue
		}
		seen[k] = true
		switch {
		case layoutAttrs[k]:
		case k == "type" && (tag == "ol" || tag == "ul" || tag == "li" || tag == "source"):
		case k == "style":
			v = safeCSS(v, true)
			if v == "" {
				continue
			}
		case k == "href" && tag == "a" && allowedURL(v, false):
		case (k == "background" || k == "src" && tag == "img") && allowedURL(v, true):
		case k == "srcset" && (tag == "source" || tag == "img"):
			v = safeSrcset(v)
			if v == "" {
				continue
			}
		default:
			continue
		}
		out.WriteString(` ` + k + `="` + html.EscapeString(v) + `"`)
		if k == "href" {
			out.WriteString(` target="_blank" rel="noopener noreferrer"`)
		}
	}
}
