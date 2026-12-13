package acp

import (
	"context"
	"fmt"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/tools"
)

// clientFS reads and writes through the client's fs/* methods.
type clientFS struct {
	s       *Server
	session string
}

func (f *clientFS) Read(ctx context.Context, path string) (string, error) {
	var res struct {
		Content string `json:"content"`
	}
	err := f.s.conn.Call(ctx, "fs/read_text_file", map[string]any{"sessionId": f.session, "path": path}, &res)
	return res.Content, err
}

func (f *clientFS) Write(ctx context.Context, path, content string) (string, error) {
	var res struct {
		Meta struct {
			Hackl struct {
				Report string `json:"report"`
			} `json:"hackl"`
		} `json:"_meta"`
	}
	err := f.s.conn.Call(ctx, "fs/write_text_file", map[string]any{"sessionId": f.session, "path": path, "content": content}, &res)
	return res.Meta.Hackl.Report, err
}

// approver turns Hackl's approvals into session/request_permission.
func (s *Server) approver(sessionID string) tools.Approver {
	return func(ctx context.Context, r tools.ApprovalRequest) tools.Approval {
		options := []map[string]string{{"optionId": "once", "name": r.ApproveLabel, "kind": "allow_once"}}
		if r.Prefix != "" && len(r.Scopes) > 0 {
			options[0]["name"] = "Allow once"
			options = append(options,
				map[string]string{"optionId": "session", "name": fmt.Sprintf("Allow %q for this session", r.Prefix), "kind": "allow_always"},
				map[string]string{"optionId": "always", "name": fmt.Sprintf("Always allow %q", r.Prefix), "kind": "allow_always"})
		}
		deny := r.DenyLabel
		if deny == "" {
			deny = "Deny"
		}
		options = append(options, map[string]string{"optionId": "reject", "name": deny, "kind": "reject_once"})
		title := r.Title
		if r.Detail != "" {
			title += "\n" + r.Detail
		}
		call := map[string]any{"toolCallId": agent.CallID(ctx), "title": title}
		if call["toolCallId"] == "" {
			call["toolCallId"] = "approval"
		}
		var res struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		// Hackl's own clients show the request as it is instead of parsing
		// it back out of the option names.
		meta := r
		meta.Risky = r.Risky || r.Unsandboxed
		params := map[string]any{"sessionId": sessionID, "toolCall": call, "options": options, "_meta": map[string]any{"hackl": meta}}
		if err := s.conn.Call(ctx, "session/request_permission", params, &res); err != nil {
			return tools.Approval{}
		}
		if res.Outcome.Outcome != "selected" {
			return tools.Approval{}
		}
		switch res.Outcome.OptionID {
		case "once":
			return tools.Approval{Approved: true, Scope: policy.Once}
		case "session":
			return tools.Approval{Approved: true, Scope: policy.Session}
		case "always":
			return tools.Approval{Approved: true, Scope: policy.Always}
		}
		return tools.Approval{}
	}
}
