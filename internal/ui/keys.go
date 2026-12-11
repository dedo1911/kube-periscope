package ui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// keyBytes translates a Bubble Tea key event into the byte sequence an
// xterm-compatible terminal would send to the remote program.
func keyBytes(k tea.KeyMsg, appCursor, bracketedPaste bool) []byte {
	var out string
	alt := k.Alt

	// xterm modifier parameter: 1 + shift(1) + alt(2) + ctrl(4)
	csiMod := func(final string, mod int) string {
		if alt {
			mod += 2
		}
		if mod == 0 {
			return "\x1b[" + final
		}
		return "\x1b[1;" + string(rune('1'+mod)) + final
	}
	arrow := func(final string, mod int) string {
		if mod == 0 && !alt && appCursor {
			return "\x1bO" + final
		}
		return csiMod(final, mod)
	}
	tilde := func(n string, mod int) string {
		if alt {
			mod += 2
		}
		if mod == 0 {
			return "\x1b[" + n + "~"
		}
		return "\x1b[" + n + ";" + string(rune('1'+mod)) + "~"
	}

	switch k.Type {
	case tea.KeyRunes:
		s := string(k.Runes)
		if k.Paste {
			s = strings.ReplaceAll(s, "\r\n", "\r")
			s = strings.ReplaceAll(s, "\n", "\r")
			if bracketedPaste {
				return []byte("\x1b[200~" + s + "\x1b[201~")
			}
			return []byte(s)
		}
		if alt {
			s = "\x1b" + s
		}
		return []byte(s)
	case tea.KeySpace:
		out = " "
		if alt {
			out = "\x1b "
		}
		return []byte(out)
	case tea.KeyUp:
		out = arrow("A", 0)
	case tea.KeyDown:
		out = arrow("B", 0)
	case tea.KeyRight:
		out = arrow("C", 0)
	case tea.KeyLeft:
		out = arrow("D", 0)
	case tea.KeyShiftUp:
		out = arrow("A", 1)
	case tea.KeyShiftDown:
		out = arrow("B", 1)
	case tea.KeyShiftRight:
		out = arrow("C", 1)
	case tea.KeyShiftLeft:
		out = arrow("D", 1)
	case tea.KeyCtrlUp:
		out = arrow("A", 4)
	case tea.KeyCtrlDown:
		out = arrow("B", 4)
	case tea.KeyCtrlRight:
		out = arrow("C", 4)
	case tea.KeyCtrlLeft:
		out = arrow("D", 4)
	case tea.KeyCtrlShiftUp:
		out = arrow("A", 5)
	case tea.KeyCtrlShiftDown:
		out = arrow("B", 5)
	case tea.KeyCtrlShiftRight:
		out = arrow("C", 5)
	case tea.KeyCtrlShiftLeft:
		out = arrow("D", 5)
	case tea.KeyHome:
		out = arrow("H", 0)
	case tea.KeyEnd:
		out = arrow("F", 0)
	case tea.KeyShiftHome:
		out = csiMod("H", 1)
	case tea.KeyShiftEnd:
		out = csiMod("F", 1)
	case tea.KeyCtrlHome:
		out = csiMod("H", 4)
	case tea.KeyCtrlEnd:
		out = csiMod("F", 4)
	case tea.KeyCtrlShiftHome:
		out = csiMod("H", 5)
	case tea.KeyCtrlShiftEnd:
		out = csiMod("F", 5)
	case tea.KeyPgUp:
		out = tilde("5", 0)
	case tea.KeyPgDown:
		out = tilde("6", 0)
	case tea.KeyCtrlPgUp:
		out = tilde("5", 4)
	case tea.KeyCtrlPgDown:
		out = tilde("6", 4)
	case tea.KeyDelete:
		out = tilde("3", 0)
	case tea.KeyInsert:
		out = tilde("2", 0)
	case tea.KeyShiftTab:
		out = "\x1b[Z"
	case tea.KeyF1:
		out = "\x1bOP"
	case tea.KeyF2:
		out = "\x1bOQ"
	case tea.KeyF3:
		out = "\x1bOR"
	case tea.KeyF4:
		out = "\x1bOS"
	case tea.KeyF5:
		out = tilde("15", 0)
	case tea.KeyF6:
		out = tilde("17", 0)
	case tea.KeyF7:
		out = tilde("18", 0)
	case tea.KeyF8:
		out = tilde("19", 0)
	case tea.KeyF9:
		out = tilde("20", 0)
	case tea.KeyF10:
		out = tilde("21", 0)
	case tea.KeyF11:
		out = tilde("23", 0)
	case tea.KeyF12:
		out = tilde("24", 0)
	default:
		// Control characters (ctrl+letter, enter, tab, backspace, esc)
		// have KeyType equal to their ASCII code.
		if k.Type >= 0 && k.Type <= 127 {
			b := []byte{byte(k.Type)}
			if alt {
				b = append([]byte{0x1b}, b...)
			}
			return b
		}
		return nil
	}
	return []byte(out)
}
