package winpackage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type infLine struct {
	key    string
	fields []string
}

type infDocument struct {
	sections  map[string][]infLine
	tokens    map[string]string
	localized map[string]bool
}

func parseINF(data []byte) (infDocument, error) {
	doc := infDocument{map[string][]infLine{}, map[string]string{}, map[string]bool{}}
	text, err := decodeINF(data)
	if err != nil {
		return doc, err
	}
	var section string
	var continued []string
	for index, raw := range strings.Split(text, "\n") {
		if at, err := infDelimiter(raw, ';'); err != nil {
			return doc, fmt.Errorf("line %d: %w", index+1, err)
		} else if at >= 0 {
			raw = raw[:at]
		}
		line := trimINF(raw)
		if line == "" {
			continue
		}
		if part, more := strings.CutSuffix(line, `\`); more {
			continued = append(continued, part)
			continue
		}
		if len(continued) != 0 {
			line = strings.Join(append(continued, line), "")
			continued = continued[:0]
		}
		if strings.HasPrefix(line, "[") {
			name, complete := strings.CutSuffix(line[1:], "]")
			section = foldINF(trimINF(name))
			if !complete || section == "" || strings.ContainsAny(section, "[]%\"") {
				return doc, fmt.Errorf("line %d: invalid section name", index+1)
			}
			if _, exists := doc.sections[section]; exists {
				return doc, fmt.Errorf("line %d: duplicate [%s] section", index+1, section)
			}
			doc.sections[section] = nil
			continue
		}
		if section == "" {
			return doc, fmt.Errorf("line %d: entry outside a section", index+1)
		}
		entry, err := parseINFLine(line)
		if err != nil {
			return doc, fmt.Errorf("line %d: %w", index+1, err)
		}
		doc.sections[section] = append(doc.sections[section], entry)
	}
	if len(continued) != 0 {
		return doc, errors.New("unterminated INF continuation")
	}
	if err := doc.readStrings(); err != nil {
		return doc, err
	}
	return doc, nil
}

func decodeINF(data []byte) (string, error) {
	var text string
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}), bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		var order binary.ByteOrder = binary.LittleEndian
		if data[0] == 0xfe {
			order = binary.BigEndian
		}
		data = data[2:]
		if len(data)%2 != 0 {
			return "", errors.New("truncated UTF-16")
		}
		units := make([]uint16, len(data)/2)
		for index := range units {
			units[index] = order.Uint16(data[index*2:])
		}
		for index, unit := range units {
			if unit >= 0xd800 && unit <= 0xdbff && (index+1 >= len(units) || units[index+1] < 0xdc00 || units[index+1] > 0xdfff) ||
				unit >= 0xdc00 && unit <= 0xdfff && (index == 0 || units[index-1] < 0xd800 || units[index-1] > 0xdbff) {
				return "", errors.New("unpaired UTF-16 surrogate")
			}
		}
		text = string(utf16.Decode(units))
	default:
		data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
		if !utf8.Valid(data) {
			return "", errors.New("expected UTF-8 or BOM-marked UTF-16")
		}
		text = string(data)
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, char := range text {
		if unicode.IsControl(char) && char != '\n' && char != '\t' {
			return "", errors.New("unexpected INF control character")
		}
	}
	return text, nil
}

func parseINFLine(line string) (infLine, error) {
	var entry infLine
	at, err := infDelimiter(line, '=')
	if err != nil {
		return entry, err
	}
	if at >= 0 {
		entry.key = foldINF(trimINF(line[:at]))
		if entry.key == "" || strings.ContainsAny(entry.key, `,"`) {
			return entry, errors.New("invalid directive key")
		}
		line = line[at+1:]
	}
	for {
		at, err := infDelimiter(line, ',')
		if err != nil {
			return entry, err
		}
		field := line
		if at >= 0 {
			field = line[:at]
		}
		field = trimINF(field)
		if strings.HasPrefix(field, `"`) && strings.HasSuffix(field, `"`) && len(field) >= 2 {
			field = field[1 : len(field)-1]
			if strings.Contains(strings.ReplaceAll(field, `""`, ""), `"`) {
				return entry, errors.New("invalid quote in field")
			}
			field = strings.ReplaceAll(field, `""`, `"`)
		} else if strings.Contains(field, `"`) {
			return entry, errors.New("invalid quoted field")
		}
		entry.fields = append(entry.fields, field)
		if at < 0 {
			return entry, nil
		}
		line = line[at+1:]
	}
}

func infDelimiter(line string, delimiter byte) (int, error) {
	quoted := false
	for index := 0; index < len(line); index++ {
		if line[index] == '"' {
			quoted = !quoted
		} else if !quoted && line[index] == '%' {
			if end := strings.IndexByte(line[index+1:], '%'); end >= 0 {
				index += end + 1
			}
		} else if !quoted && line[index] == delimiter {
			return index, nil
		}
	}
	if quoted {
		return -1, errors.New("unterminated quote")
	}
	return -1, nil
}

func (doc infDocument) readStrings() error {
	for _, entry := range doc.sections["strings"] {
		if entry.key == "" || len(entry.fields) != 1 {
			return errors.New("invalid [Strings] entry")
		}
		if _, exists := doc.tokens[entry.key]; exists {
			return fmt.Errorf("duplicate [Strings] token %%%s%%", entry.key)
		}
		doc.tokens[entry.key] = entry.fields[0]
	}
	for section, lines := range doc.sections {
		if strings.HasPrefix(section, "strings.") {
			for _, entry := range lines {
				base, exists := doc.tokens[entry.key]
				if !exists || len(entry.fields) != 1 || entry.fields[0] != base {
					doc.localized[entry.key] = true
				}
			}
		}
	}
	return nil
}

func (doc infDocument) expand(value string) (string, error) {
	var result strings.Builder
	for {
		plain, after, hasToken := strings.Cut(value, "%")
		result.WriteString(plain)
		if !hasToken {
			return result.String(), nil
		}
		token, rest, closed := strings.Cut(after, "%")
		key := foldINF(token)
		replacement, exists := doc.tokens[key]
		if !closed || doc.localized[key] || exists && strings.Contains(replacement, "%") {
			return "", fmt.Errorf("ambiguous or unsupported structural INF token %%%s%%", token)
		}
		if !exists {
			if token != "12" && token != "13" {
				return "", fmt.Errorf("undefined structural INF token %%%s%%", token)
			}
			replacement = "%" + token + "%"
		}
		if result.Len()+len(replacement)+len(rest) > 4096 {
			return "", errors.New("expanded INF field is too long")
		}
		result.WriteString(replacement)
		value = rest
	}
}

func (doc infDocument) values(section, key string) [][]string {
	var result [][]string
	for _, line := range doc.sections[section] {
		if key == line.key {
			result = append(result, line.fields)
		}
	}
	return result
}

func (doc infDocument) required(section, key string) (string, error) {
	values := doc.values(section, key)
	if len(values) != 1 || len(values[0]) != 1 || values[0][0] == "" {
		return "", fmt.Errorf("[%s] requires exactly one %s value", section, key)
	}
	return doc.expand(values[0][0])
}

func infUint(value string) (uint64, error) {
	if number, hex := strings.CutPrefix(foldINF(value), "0x"); hex {
		return strconv.ParseUint(number, 16, 32)
	}
	return strconv.ParseUint(value, 10, 32)
}

func foldINF(value string) string {
	return strings.Map(func(char rune) rune {
		if char >= 'A' && char <= 'Z' {
			return char + ('a' - 'A')
		}
		return char
	}, value)
}

func trimINF(value string) string {
	return strings.Trim(value, " \t")
}
