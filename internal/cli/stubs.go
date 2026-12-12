package cli

import "errors"

// ACP serves the Agent Client Protocol on stdio.
func ACP(a Args) (int, error) { return 1, errors.New("acp is not ported yet") }

// LSP serves inline completion on stdio.
func LSP(a Args) (int, error) { return 1, errors.New("lsp is not ported yet") }
