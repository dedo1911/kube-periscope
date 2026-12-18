package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// togglePause pauses the rollouts of a deployment, or resumes them.
func (m *Model) togglePause(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		paused, err := c.Paused(ctx, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		verb, done := "Pause", "paused"
		msg := "Pause the rollouts of " + objName(r, row) + "?\nChanges to its pods (image, variables, a restart) wait until it is resumed; a rollout in progress stops where it is."
		if paused {
			verb, done = "Resume", "resumed"
			msg = "Resume the rollouts of " + objName(r, row) + "?\nWhat changed while it was paused is rolled out now."
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.ask(row.Name, msg, verb, func(*Model) tea.Cmd {
				return func() tea.Msg {
					ctx, cancel := contextTimeout(15 * time.Second)
					defer cancel()
					if err := c.SetPaused(ctx, row.Namespace, row.Name, !paused); err != nil {
						return statusMsg{err.Error(), true}
					}
					return statusMsg{"rollouts of " + objName(r, row) + " " + done, false}
				}
			})
			return nil
		}}
	}
}

// resizeClaim asks for the new size of a persistent volume claim.
func (m *Model) resizeClaim(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		size, err := c.ClaimSize(ctx, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		if size.Fixed {
			return statusMsg{fmt.Sprintf("the storage class %s does not let its volumes grow (allowVolumeExpansion)", size.Class), true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			title := "New size of " + objName(r, row) + ". A volume can grow, not shrink:"
			m.overlay = newPrompt(title, size.Requested.String(), func(m *Model, v string) tea.Cmd {
				q, err := size.Grow(strings.TrimSpace(v))
				if err != nil {
					return m.errStatus(err)
				}
				return m.typeName(row.Name, fmt.Sprintf("Grow %s to %s", objName(r, row), q.String()), func(*Model) tea.Cmd {
					return func() tea.Msg {
						ctx, cancel := contextTimeout(15 * time.Second)
						defer cancel()
						if err := c.ResizeClaim(ctx, row.Namespace, row.Name, q); err != nil {
							return statusMsg{err.Error(), true}
						}
						return statusMsg{fmt.Sprintf("%s is growing to %s: V shows how it goes", objName(r, row), q.String()), false}
					}
				})
			})
			return nil
		}}
	}
}
