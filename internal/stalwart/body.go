package stalwart

import (
	"html"
	"strings"
	"unicode/utf8"

	htmlnode "golang.org/x/net/html"
)

func readHTML(body string, formatted bool) (string, string) {
	document, err := htmlnode.Parse(strings.NewReader(body))
	if err != nil {
		return "", ""
	}
	var text, markup strings.Builder
	var visit func(*htmlnode.Node)
	visit = func(node *htmlnode.Node) {
		tag := ""
		lineBreak := false
		switch node.Type {
		case htmlnode.TextNode:
			text.WriteString(node.Data)
			if formatted {
				markup.WriteString(html.EscapeString(node.Data))
			}
			return
		case htmlnode.ElementNode:
			if node.Namespace != "" {
				return
			}
			switch node.Data {
			case "head", "script", "style", "template", "noscript", "iframe", "object", "embed", "form", "textarea", "canvas", "audio", "video":
				return
			case "p", "div", "ul", "ol", "li", "pre", "blockquote", "h1", "h2", "h3", "h4", "h5", "h6", "table", "tr", "td", "th", "br", "hr":
				lineBreak = true
				tag = node.Data
			case "strong", "b", "em", "i", "u", "s", "code", "sub", "sup", "tbody", "thead", "tfoot":
				tag = node.Data
			}
		}
		if formatted && tag != "" {
			markup.WriteString("<" + tag + ">")
		}
		if lineBreak && text.Len() != 0 {
			text.WriteByte('\n')
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
		if formatted && tag != "" && tag != "br" && tag != "hr" {
			markup.WriteString("</" + tag + ">")
		}
		if lineBreak && tag != "br" && tag != "hr" {
			text.WriteByte('\n')
		}
	}
	visit(document)
	return strings.TrimSpace(text.String()), strings.TrimSpace(markup.String())
}

func limitUTF8(value string, maximum int) (string, bool) {
	if len(value) <= maximum {
		return value, false
	}
	for maximum > 0 && !utf8.RuneStart(value[maximum]) {
		maximum--
	}
	return value[:maximum], true
}

func (item email) body(parts []part, limit int, formatted bool) (string, bool) {
	var output strings.Builder
	truncated := false
	remaining := limit
	for _, section := range parts {
		value := item.BodyValues[section.PartID]
		if output.Len() != 0 && remaining > 0 {
			output.WriteByte('\n')
			remaining--
		}
		raw, clipped := limitUTF8(value.Value, remaining)
		remaining -= len(raw)
		truncated = truncated || value.IsTruncated || clipped
		if strings.EqualFold(section.Type, "text/html") {
			text, markup := readHTML(raw, formatted)
			if formatted {
				output.WriteString(markup)
			} else {
				output.WriteString(text)
			}
		} else if formatted {
			output.WriteString(html.EscapeString(raw))
		} else {
			output.WriteString(raw)
		}
		if clipped {
			break
		}
	}
	return output.String(), truncated
}
