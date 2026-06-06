// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package commands

import (
	"reflect"
	"testing"
)

const (
	cmdLGTM    = "lgtm"
	cmdApprove = "approve"
)

func TestParse(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
		want []Command
	}{
		{
			name: "empty",
			in:   "",
			want: nil,
		},
		{
			name: "single lgtm",
			in:   "/lgtm",
			want: []Command{{Name: cmdLGTM, Line: 1}},
		},
		{
			name: "lgtm with leading whitespace",
			in:   "   /lgtm   ",
			want: []Command{{Name: cmdLGTM, Line: 1}},
		},
		{
			name: "cancel",
			in:   "/lgtm cancel",
			want: []Command{{Name: cmdLGTM, Cancel: true, Line: 1}},
		},
		{
			name: "cancel case-insensitive",
			in:   "/approve CANCEL",
			want: []Command{{Name: cmdApprove, Cancel: true, Line: 1}},
		},
		{
			name: "multiple commands",
			in:   "/lgtm\nthanks!\n/approve",
			want: []Command{
				{Name: cmdLGTM, Line: 1},
				{Name: cmdApprove, Line: 3},
			},
		},
		{
			name: "ignores quoted",
			in:   "> /lgtm\n/approve",
			want: []Command{{Name: cmdApprove, Line: 2}},
		},
		{
			name: "only first token on line must be a slash",
			in:   "nope /lgtm\n/approve",
			want: []Command{{Name: cmdApprove, Line: 2}},
		},
		{
			name: "args preserved",
			in:   "/assign @alice @bob",
			want: []Command{{
				Name: "assign",
				Args: []string{"@alice", "@bob"},
				Line: 1,
			}},
		},
		{
			name: "args with cancel stripped",
			in:   "/approve no-issue cancel",
			want: []Command{{
				Name:   cmdApprove,
				Args:   []string{"no-issue"},
				Cancel: true,
				Line:   1,
			}},
		},
		{
			name: "bare slash ignored",
			in:   "/\n/lgtm",
			want: []Command{{Name: cmdLGTM, Line: 2}},
		},
		{
			name: "invalid name ignored",
			in:   "/1bad\n/ok",
			want: []Command{{Name: "ok", Line: 2}},
		},
		{
			name: "dashes and underscores allowed",
			in:   "/ok-to-test\n/some_cmd",
			want: []Command{
				{Name: "ok-to-test", Line: 1},
				{Name: "some_cmd", Line: 2},
			},
		},
		{
			name: "name lowercased",
			in:   "/LGTM",
			want: []Command{{Name: cmdLGTM, Line: 1}},
		},
		{
			name: "help variant normalised",
			in:   "/lgtm help",
			want: []Command{{Name: helpCommand, Args: []string{cmdLGTM}, Line: 1}},
		},
		{
			name: "help variant case-insensitive",
			in:   "/APPROVE HELP",
			want: []Command{{Name: helpCommand, Args: []string{cmdApprove}, Line: 1}},
		},
		{
			name: "help topic form untouched",
			in:   "/help lgtm",
			want: []Command{{Name: helpCommand, Args: []string{cmdLGTM}, Line: 1}},
		},
		{
			name: "bare help untouched",
			in:   "/help",
			want: []Command{{Name: helpCommand, Line: 1}},
		},
		{
			name: "help with extra args not normalised",
			in:   "/assign @alice help",
			want: []Command{{
				Name: "assign",
				Args: []string{"@alice", "help"},
				Line: 1,
			}},
		},
		{
			name: "help with cancel not normalised",
			in:   "/lgtm help cancel",
			want: []Command{{
				Name:   cmdLGTM,
				Args:   []string{"help"},
				Cancel: true,
				Line:   1,
			}},
		},
		{
			name: "crlf line endings",
			in:   "/lgtm\r\n/approve\r\n",
			want: []Command{
				{Name: cmdLGTM, Line: 1},
				{Name: cmdApprove, Line: 2},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Parse(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Parse(%q)\n got: %#v\nwant: %#v", tc.in, got, tc.want)
			}
		})
	}
}
