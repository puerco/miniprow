// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package commands parses Prow-style slash commands from pull request
// comments. A single comment may contain multiple commands, each on its
// own line. Commands have the form:
//
//	/name [arg1 arg2 ...]
//
// A trailing "cancel" argument is recognised as a distinct cancellation
// of the command (e.g. "/lgtm cancel"). A sole "help" argument is
// normalised to the help command (e.g. "/lgtm help" parses as
// "/help lgtm") so that asking how to use a command never executes it.
// The parser does no GitHub API calls and makes no authorisation
// decisions.
package commands

import (
	"bufio"
	"strings"
)

// helpCommand is the name of the help command, the target of the
// "/<name> help" normalisation.
const helpCommand = "help"

// Command is a single slash command parsed from a comment.
type Command struct {
	// Name is the command name without the leading slash, lower-cased
	// (e.g. "lgtm", "approve").
	Name string

	// Args holds any whitespace-separated arguments that follow the
	// command name, preserving their original order and case.
	Args []string

	// Cancel is true when the last argument is the literal "cancel"
	// (case-insensitive). When Cancel is true, the "cancel" token is
	// not included in Args.
	Cancel bool

	// Line is the 1-indexed line number of the comment body where the
	// command was found. Useful for diagnostics.
	Line int
}

// Parse extracts all slash commands from a comment body. Only lines
// whose first non-whitespace token starts with "/" are considered.
// Lines that start with ">" (quoted replies) are skipped so that quoted
// prior commands are not re-executed.
func Parse(body string) []Command {
	var out []Command

	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	line := 0
	for scanner.Scan() {
		line++
		raw := scanner.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			continue
		}
		if !strings.HasPrefix(trimmed, "/") {
			continue
		}

		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}

		name := strings.TrimPrefix(fields[0], "/")
		if !isCommandName(name) {
			continue
		}

		args := fields[1:]
		cancel := false
		if n := len(args); n > 0 && strings.EqualFold(args[n-1], "cancel") {
			cancel = true
			args = args[:n-1]
		}
		if len(args) == 0 {
			args = nil
		}

		// Normalise "/<name> help" to "/help <name>" so plugins never
		// act on a command whose author was asking how to use it.
		name = strings.ToLower(name)
		if name != helpCommand && !cancel && len(args) == 1 && strings.EqualFold(args[0], helpCommand) {
			args = []string{name}
			name = helpCommand
		}

		out = append(out, Command{
			Name:   name,
			Args:   args,
			Cancel: cancel,
			Line:   line,
		})
	}

	return out
}

// isCommandName reports whether s is a plausible slash-command name.
// Command names are ASCII letters, digits, '-' or '_', and must start
// with a letter.
func isCommandName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		case r == '-' || r == '_':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
