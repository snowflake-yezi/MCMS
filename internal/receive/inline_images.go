package receive

import (
	"context"
	"encoding/base64"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
	"mcms/internal/stalwart"
)

const inlineBudget = 3 << 20

var cssCID = regexp.MustCompile(`(?i)url\(\s*["']?(cid:[^()\s"']+)["']?\s*\)`)

func expandInlineImages(ctx context.Context, msg stalwart.Message, download func(context.Context, string) (io.ReadCloser, error)) string {
	if msg.HTML == "" || len(msg.InlineParts) == 0 {
		return msg.HTML
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	parts := map[string]stalwart.InlinePart{}
	for _, p := range msg.InlineParts {
		p.Type = strings.ToLower(p.Type)
		switch p.Type {
		case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/avif":
			parts[p.CID] = p
		}
	}
	remaining := int64(inlineBudget)
	cache := map[string]string{}
	// Limit serialized growth too: one large CID can appear thousands of times.
	outputBudget := base64.StdEncoding.EncodedLen(inlineBudget) + 20*64
	resolve := func(ref string) string {
		if len(ref) <= 4 || !strings.EqualFold(ref[:4], "cid:") {
			return ref
		}
		id, err := url.PathUnescape(ref[4:])
		if err != nil {
			return ref
		}
		id = strings.ToLower(strings.Trim(id, "<>"))
		part, ok := parts[id]
		if !ok {
			return ref
		}
		data, cached := cache[id]
		if !cached {
			if len(cache) >= 20 || ctx.Err() != nil || remaining <= 0 || part.Size > remaining {
				return ref
			}
			cache[id] = ""
			stream, err := download(ctx, part.BlobID)
			if err != nil {
				return ref
			}
			limit := remaining
			if part.Size > 0 && part.Size < remaining {
				limit = part.Size + 1
			}
			bytes, err := io.ReadAll(io.LimitReader(stream, limit))
			stream.Close()
			remaining -= int64(len(bytes))
			if err != nil || len(bytes) == 0 || part.Size > 0 && int64(len(bytes)) != part.Size || part.Size == 0 && int64(len(bytes)) == limit {
				return ref
			}
			data = "data:" + part.Type + ";base64," + base64.StdEncoding.EncodeToString(bytes)
			cache[id] = data
		}
		if data == "" || len(data) > outputBudget {
			return ref
		}
		outputBudget -= len(data)
		return data
	}
	rewriteCSS := func(s string) string {
		return cssCID.ReplaceAllStringFunc(s, func(match string) string {
			ref := cssCID.FindStringSubmatch(match)[1]
			return strings.Replace(match, ref, resolve(ref), 1)
		})
	}
	// Work on tokens of server-sanitized markup so CID-like content in text,
	// links and unrelated attributes never triggers a blob download.
	z := html.NewTokenizer(strings.NewReader(msg.HTML))
	var out strings.Builder
	inStyle := false
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			break
		}
		raw := string(z.Raw())
		switch kind {
		case html.StartTagToken, html.SelfClosingTagToken:
			token := z.Token()
			inStyle = token.Data == "style"
			changed := false
			for i, a := range token.Attr {
				value := a.Val
				switch a.Key {
				case "src", "background":
					value = resolve(value)
				case "srcset":
					// The sanitizer joins validated candidates with a comma and space.
					candidates := strings.Split(value, ", ")
					for i, candidate := range candidates {
						ref, descriptor, found := strings.Cut(candidate, " ")
						candidates[i] = resolve(ref)
						if found {
							candidates[i] += " " + descriptor
						}
					}
					value = strings.Join(candidates, ", ")
				case "style":
					value = rewriteCSS(value)
				}
				if value != a.Val {
					token.Attr[i].Val = value
					changed = true
				}
			}
			if changed {
				raw = token.String()
			}
		case html.TextToken:
			if inStyle {
				raw = rewriteCSS(raw)
			}
		case html.EndTagToken:
			inStyle = false
		}
		out.WriteString(raw)
	}
	return out.String()
}
