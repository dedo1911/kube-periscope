package ui

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// formatJSONLog renders a JSON log line as "time LEVEL message key=value…",
// keeping the order of the other fields. Lines that are not a JSON object
// are returned as they are.
func formatJSONLog(line string) string {
	s := strings.TrimSpace(line)
	if !strings.HasPrefix(s, "{") {
		return line
	}
	dec := json.NewDecoder(strings.NewReader(s))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return line
	}
	var ts, level, msg string
	var rest []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return line
		}
		key, _ := k.(string)
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return line
		}
		v := jsonText(raw)
		switch low := strings.ToLower(key); {
		case ts == "" && (low == "ts" || low == "time" || low == "timestamp" || low == "@timestamp"):
			ts = v
		case level == "" && (low == "level" || low == "lvl" || low == "severity"):
			level = v
		case msg == "" && (low == "msg" || low == "message"):
			msg = v
		default:
			if strings.ContainsAny(v, " =") && !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[") {
				v = strconv.Quote(v)
			}
			rest = append(rest, styleDim.Render(key+"=")+v)
		}
	}
	if _, err := dec.Token(); err != nil || dec.More() {
		return line
	}
	var parts []string
	if ts != "" {
		parts = append(parts, styleDim.Render(ts))
	}
	if level != "" {
		name, st := logLevel(level)
		parts = append(parts, st.Render(name))
	}
	if msg != "" {
		parts = append(parts, msg)
	}
	return cleanLine(strings.Join(append(parts, rest...), " "))
}

// jsonText is a value without the quotes of a string.
func jsonText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// logLevel is the name and color of a level; the numbers are those of pino
// and bunyan.
func logLevel(l string) (string, lipgloss.Style) {
	if n, err := strconv.Atoi(l); err == nil && n >= 10 {
		names := []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}
		l = names[min(n/10, len(names))-1]
	}
	l = strings.ToUpper(l)
	switch {
	case strings.HasPrefix(l, "ERR"), strings.HasPrefix(l, "FATAL"), strings.HasPrefix(l, "CRIT"), strings.HasPrefix(l, "PANIC"), l == "DPANIC", l == "ALERT", l == "EMERGENCY":
		return l, styleErr
	case strings.HasPrefix(l, "WARN"):
		return l, styleWarn
	case strings.HasPrefix(l, "INFO"), l == "NOTICE":
		return l, styleOK
	}
	return l, styleDim
}
