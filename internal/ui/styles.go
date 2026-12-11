package ui

import "github.com/charmbracelet/lipgloss"

var (
	colAccent = lipgloss.Color("39") // kubernetes blue
	colDim    = lipgloss.Color("243")
	colBorder = lipgloss.Color("238")
	colOK     = lipgloss.Color("78")
	colErr    = lipgloss.Color("203")
	colWarn   = lipgloss.Color("214")
	colKey    = lipgloss.Color("117")
	colText   = lipgloss.Color("252")
	colDark   = lipgloss.Color("16")

	styleAccent = lipgloss.NewStyle().Foreground(colAccent)
	styleDim    = lipgloss.NewStyle().Foreground(colDim)
	styleTitle  = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
	styleErr    = lipgloss.NewStyle().Foreground(colErr)
	styleWarn   = lipgloss.NewStyle().Foreground(colWarn)
	styleOK     = lipgloss.NewStyle().Foreground(colOK)
	styleBold   = lipgloss.NewStyle().Bold(true)
	styleYKey   = lipgloss.NewStyle().Foreground(colKey)
	styleMatch  = lipgloss.NewStyle().Background(colWarn).Foreground(colDark)

	styleSection = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Bold(true)
	styleHeader  = lipgloss.NewStyle().Foreground(colDim).Bold(true)
	styleSorted  = lipgloss.NewStyle().Foreground(colAccent).Bold(true)

	styleSelected = lipgloss.NewStyle().Background(lipgloss.Color("237")).Bold(true)
	styleSelFocus = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true)

	styleTabActive   = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true)
	styleTabInactive = lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("250"))
	styleTabClose    = lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(colDim)

	styleTop     = lipgloss.NewStyle().Background(lipgloss.Color("235")).Foreground(lipgloss.Color("250"))
	styleTopName = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true)
	styleTopItem = lipgloss.NewStyle().Background(lipgloss.Color("237")).Foreground(colText)
	styleRO      = lipgloss.NewStyle().Background(colWarn).Foreground(colDark).Bold(true)

	styleBar   = lipgloss.NewStyle().Background(lipgloss.Color("235")).Foreground(lipgloss.Color("250"))
	styleMode  = lipgloss.NewStyle().Background(colAccent).Foreground(colDark).Bold(true).Padding(0, 1)
	stylePref  = lipgloss.NewStyle().Background(colWarn).Foreground(colDark).Bold(true).Padding(0, 1)
	styleBarKy = lipgloss.NewStyle().Background(lipgloss.Color("235")).Foreground(colAccent).Bold(true)

	styleButton   = lipgloss.NewStyle().Background(lipgloss.Color("237")).Foreground(colText)
	styleButtonOn = lipgloss.NewStyle().Background(lipgloss.Color("24")).Foreground(colText).Bold(true)
)
