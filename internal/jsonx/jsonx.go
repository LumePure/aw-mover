package jsonx

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type StringVisit struct {
	Pointer string
	Value   string
}

func VisitStrings(value any, visit func(StringVisit)) {
	visitStrings(value, "", visit)
}

func visitStrings(value any, pointer string, visit func(StringVisit)) {
	switch typed := value.(type) {
	case string:
		visit(StringVisit{Pointer: pointer, Value: typed})
	case []any:
		for index, item := range typed {
			visitStrings(item, pointer+"/"+strconv.Itoa(index), visit)
		}
	case map[string]any:
		for key, item := range typed {
			visitStrings(item, pointer+"/"+escapePointer(key), visit)
		}
	}
}

func RewriteStrings(value any, rewrite func(pointer, value string) (string, bool)) int {
	return rewriteStrings(value, "", rewrite)
}

func rewriteStrings(value any, pointer string, rewrite func(pointer, value string) (string, bool)) int {
	count := 0
	switch typed := value.(type) {
	case []any:
		for index, item := range typed {
			itemPointer := pointer + "/" + strconv.Itoa(index)
			if text, ok := item.(string); ok {
				if replacement, changed := rewrite(itemPointer, text); changed {
					typed[index] = replacement
					count++
				}
				continue
			}
			count += rewriteStrings(item, itemPointer, rewrite)
		}
	case map[string]any:
		for key, item := range typed {
			itemPointer := pointer + "/" + escapePointer(key)
			if text, ok := item.(string); ok {
				if replacement, changed := rewrite(itemPointer, text); changed {
					typed[key] = replacement
					count++
				}
				continue
			}
			count += rewriteStrings(item, itemPointer, rewrite)
		}
	}
	return count
}

func Decode(data []byte) (any, error) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	return value, nil
}

func Encode(value any) ([]byte, error) {
	return json.MarshalIndent(value, "", "  ")
}

func escapePointer(value string) string {
	value = strings.ReplaceAll(value, "~", "~0")
	return strings.ReplaceAll(value, "/", "~1")
}
