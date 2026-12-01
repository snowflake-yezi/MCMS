package domaincore

import (
	"errors"
	"strconv"
	"strings"
)

func parseZone(zone string) ([]Record, error) {
	lines := strings.Split(zone, "\n")
	result := make([]Record, 0, len(lines))
	for index := 0; index < len(lines); index++ {
		line := strings.TrimSpace(lines[index])
		if line == "" {
			continue
		}
		name, rest, ok := strings.Cut(line, " IN ")
		if !ok {
			return nil, errors.New("invalid Stalwart DNS zone record")
		}
		kind, value, ok := strings.Cut(rest, " ")
		if !ok {
			return nil, errors.New("missing DNS zone record value")
		}
		value = strings.TrimSpace(value)
		if kind == "TXT" {
			if value == "(" {
				var joined strings.Builder
				for index++; index < len(lines); index++ {
					fragment := strings.TrimSpace(lines[index])
					if fragment == ")" {
						break
					}
					decoded, err := strconv.Unquote(fragment)
					if err != nil {
						return nil, errors.New("invalid quoted DNS TXT fragment")
					}
					joined.WriteString(decoded)
				}
				if index == len(lines) {
					return nil, errors.New("unterminated DNS TXT record")
				}
				value = joined.String()
			} else {
				decoded, err := strconv.Unquote(value)
				if err != nil {
					return nil, errors.New("invalid quoted DNS TXT record")
				}
				value = decoded
			}
		}
		result = append(result, Record{Type: kind, Name: strings.TrimSuffix(name, "."), Value: value})
	}
	return result, nil
}
