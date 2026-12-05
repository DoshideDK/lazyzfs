package tui

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"text/template"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dk/zfs-tui/internal/config"
)

// TemplateData provides variables available to external tool command templates.
type TemplateData struct {
	Path     string
	SnapPath string
	LivePath string
}

type execFinishedMsg struct {
	tool string
	err  error
}

// ExpandCommandTemplate renders each argument template using Go's text/template.
func ExpandCommandTemplate(tmplArgs []string, data TemplateData) ([]string, error) {
	if len(tmplArgs) == 0 {
		return nil, fmt.Errorf("empty external tool command template")
	}
	out := make([]string, 0, len(tmplArgs))
	for i, raw := range tmplArgs {
		tmpl, err := template.New(fmt.Sprintf("arg_%d", i)).Option("missingkey=error").Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parse command template %q: %w", raw, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return nil, fmt.Errorf("execute command template %q: %w", raw, err)
		}
		out = append(out, buf.String())
	}
	return out, nil
}

func execExplorerCmd(cfg *config.Config, targetPath string) tea.Cmd {
	args, err := ExpandCommandTemplate(cfg.Tools.Explorer, TemplateData{
		Path:     targetPath,
		SnapPath: targetPath,
	})
	if err != nil {
		return func() tea.Msg {
			return execFinishedMsg{tool: "explorer", err: fmt.Errorf("expand explorer command: %w", err)}
		}
	}
	cmd := exec.Command(args[0], args[1:]...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execFinishedMsg{tool: args[0], err: err}
	})
}

func execDifftoolCmd(cfg *config.Config, snapPath, livePath string) tea.Cmd {
	args, err := ExpandCommandTemplate(cfg.Tools.Difftool, TemplateData{
		Path:     snapPath,
		SnapPath: snapPath,
		LivePath: livePath,
	})
	if err != nil {
		return func() tea.Msg {
			return execFinishedMsg{tool: "difftool", err: fmt.Errorf("expand difftool command: %w", err)}
		}
	}
	cmd := exec.Command(args[0], args[1:]...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execFinishedMsg{tool: args[0], err: err}
	})
}

func execShellCmd(targetDir string) tea.Cmd {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell)
	if targetDir != "" {
		cmd.Dir = targetDir
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execFinishedMsg{tool: shell, err: err}
	})
}
