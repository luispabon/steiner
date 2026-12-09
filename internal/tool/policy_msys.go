package tool

import "strings"

// translateMSYSPath rewrites an MSYS drive path such as /c/Users/x into the
// native Windows form C:\Users\x when windows is true. Only a leading single
// slash followed by one ASCII letter and then a slash or the end of the string
// is translated; anything else is returned unchanged.
func translateMSYSPath(raw string, windows bool) string {
	if !windows || len(raw) < 2 || raw[0] != '/' {
		return raw
	}
	letter := raw[1]
	if !isASCIILetter(letter) {
		return raw
	}
	if len(raw) > 2 && raw[2] != '/' {
		return raw
	}
	drive := strings.ToUpper(string(letter)) + `:\`
	if len(raw) == 2 {
		return drive
	}
	return drive + strings.ReplaceAll(raw[3:], "/", `\`)
}

// translateMSYSToolInput rewrites MSYS drive paths in the path-bearing fields
// of one tool call: read, glob, and grep take path, while each mutate operation
// takes path, from, and to. Patterns, content, and every other tool argument
// are left alone.
func translateMSYSToolInput(toolName string, input map[string]any, windows bool) {
	switch toolName {
	case "read", "glob", "grep":
		translateMSYSField(input, "path", windows)
	case "mutate":
		ops, ok := input["operations"].([]any)
		if !ok {
			return
		}
		for _, rawOp := range ops {
			op, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"path", "from", "to"} {
				translateMSYSField(op, key, windows)
			}
		}
	}
}

func translateMSYSField(obj map[string]any, key string, windows bool) {
	raw, ok := obj[key].(string)
	if !ok {
		return
	}
	obj[key] = translateMSYSPath(raw, windows)
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
