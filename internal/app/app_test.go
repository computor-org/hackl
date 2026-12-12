package app

import "testing"

func TestContextWindow(t *testing.T) {
	for _, c := range []struct{ setting, server, want int }{
		{0, 0, DefaultContextTokens},
		{0, 196608, 196608},
		{65536, 196608, 65536},
		{262144, 196608, 196608},
		{65536, 0, 65536},
	} {
		if got := ContextWindow(c.setting, c.server); got != c.want {
			t.Errorf("ContextWindow(%d, %d) = %d, want %d", c.setting, c.server, got, c.want)
		}
	}
}
