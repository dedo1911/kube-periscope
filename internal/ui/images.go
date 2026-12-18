package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// changeImage asks for the container, when there are several, and its new
// image.
func (m *Model) changeImage(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		cts, err := c.Images(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		if len(cts) == 0 {
			return statusMsg{objName(r, row) + " has no containers", true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			if len(cts) == 1 {
				return m.askImage(r, row, cts[0])
			}
			var items []string
			byLabel := map[string]kube.ContainerImage{}
			for _, ct := range cts {
				l := fmt.Sprintf("%-24s %s", ct.Name, ct.Image)
				items = append(items, l)
				byLabel[l] = ct
			}
			m.overlay = newPicker("Change the image of", items, items[0], false, func(m *Model, v string) tea.Cmd {
				return m.askImage(r, row, byLabel[v])
			})
			return nil
		}}
	}
}

func (m *Model) askImage(r kube.Resource, row kube.Row, ct kube.ContainerImage) tea.Cmd {
	c := m.client
	m.overlay = newPrompt("New image of container "+ct.Name+" of "+objName(r, row)+" (its pods are replaced):", ct.Image, func(m *Model, v string) tea.Cmd {
		image := strings.TrimSpace(v)
		switch {
		case image == "" || strings.ContainsAny(image, " \t"):
			return m.setStatus("invalid image", true)
		case image == ct.Image:
			return m.setStatus("the image is the same: nothing changed", false)
		}
		return m.typeName(row.Name, "Change the image of "+ct.Name+" to "+image, func(*Model) tea.Cmd {
			return func() tea.Msg {
				ctx, cancel := contextTimeout(15 * time.Second)
				defer cancel()
				if err := c.SetImage(ctx, r, row.Namespace, row.Name, ct, image); err != nil {
					return statusMsg{err.Error(), true}
				}
				return statusMsg{objName(r, row) + ": " + ct.Name + " now uses " + image, false}
			}
		})
	})
	return nil
}
