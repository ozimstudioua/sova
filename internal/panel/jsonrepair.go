package panel

import "encoding/json"

// salvageJSON reads a model's JSON answer that ran out of tokens: it keeps
// everything up to the last complete object or array and closes the rest.
// A whole answer is read as is.
func salvageJSON(text string, into any) (cut bool, ok bool) {
	if json.Unmarshal([]byte(text), into) == nil {
		return false, true
	}
	// Where each complete value ends, and what is still open there.
	type point struct {
		at     int
		closer string
	}
	var points []point
	var stack []byte
	inString, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != c {
				return false, false
			}
			stack = stack[:len(stack)-1]
			closer := make([]byte, 0, len(stack))
			for j := len(stack) - 1; j >= 0; j-- {
				closer = append(closer, stack[j])
			}
			points = append(points, point{i + 1, string(closer)})
		}
	}
	for k := len(points) - 1; k >= 0 && k >= len(points)-300; k-- {
		p := points[k]
		if json.Unmarshal([]byte(text[:p.at]+p.closer), into) == nil {
			return true, true
		}
	}
	return false, false
}
