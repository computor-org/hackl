package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/computor-org/hackl/internal/engine"
)

func formatBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
}

// Models lists, installs or removes managed models.
func Models(a Args) (int, error) {
	ctx := context.Background()
	m := &engine.Manager{}
	if a.ModelsInstall == "" && a.ModelsRemove == "" {
		listModels(ctx, m)
		return 0, nil
	}
	return changeModel(ctx, m, a)
}

func listModels(ctx context.Context, m *engine.Manager) {
	active := engine.QuerySession(ctx)
	rec := m.Recommend()
	selected := m.Config().Model
	for _, e := range m.Models() {
		var flags []string
		if e.Present {
			flags = append(flags, "installed")
		} else {
			flags = append(flags, "missing")
		}
		if e.Alias == rec.Primary.Alias {
			flags = append(flags, "recommended")
		}
		if e.Alias == selected {
			flags = append(flags, "selected")
		}
		if active != nil && e.Alias == active.Alias {
			flags = append(flags, "active")
		}
		size := fmt.Sprintf("~%g GiB", e.ApproxSizeGB)
		if e.SizeBytes > 0 {
			size = formatBytes(e.SizeBytes)
		}
		if !e.Present && e.DownloadGB > 0 {
			flags = append(flags, fmt.Sprintf("%g GiB download, n-gram table stays on SSD", e.DownloadGB))
		}
		fmt.Printf("%-30s %10s  %s\n", e.Alias, size, strings.Join(flags, ", "))
	}
	d := m.Doctor(ctx)
	c := m.Config()
	runtime, workflow := c.Runtime, c.Workflow
	if runtime == "" {
		runtime = "llama.cpp"
	}
	if workflow == "" {
		workflow = "agentic"
	}
	fmt.Printf("\nrecommended for ~%g GiB, %s runtime, %s workflow: %s\n", d.Recommendation.BudgetGB, runtime, workflow, rec.Primary.Alias)
	for _, n := range d.Notes {
		fmt.Println("- " + n)
	}
}

// changeModel installs or removes one model.
func changeModel(ctx context.Context, m *engine.Manager, a Args) (int, error) {
	alias := a.ModelsInstall
	if alias == "" {
		alias = a.ModelsRemove
	}
	var entry *engine.ModelEntry
	for _, e := range m.Models() {
		if e.Alias == alias {
			entry = &e
		}
	}
	if entry == nil {
		return 1, fmt.Errorf("unknown model alias: %s", alias)
	}
	if a.ModelsInstall != "" {
		if entry.Present {
			fmt.Printf("%s is already installed\n", alias)
		} else {
			path, err := m.Pull(ctx, alias, func(s string) { fmt.Println(s) })
			if err != nil {
				return 1, err
			}
			fmt.Printf("installed %s: %s\n", alias, path)
		}
		if m.Config().Model == "" {
			m.SetConfig(func(c *engine.Config) { c.Model = alias })
			fmt.Printf("selected %s for the next start\n", alias)
		}
		return 0, nil
	}
	return removeModel(ctx, m, alias, entry, a.Yes)
}

func removeModel(ctx context.Context, m *engine.Manager, alias string, entry *engine.ModelEntry, yes bool) (int, error) {
	if !entry.Present {
		return 1, fmt.Errorf("%s is not installed", alias)
	}
	if s := engine.QuerySession(ctx); s != nil && (s.State == "running-external" || s.Alias == alias) {
		if s.State == "running-external" {
			return 1, fmt.Errorf("cannot remove managed model files while an adopted external server is active")
		}
		return 1, fmt.Errorf("cannot remove %s while it is active", alias)
	}
	st := m.Status(ctx)
	if st.State == "running-external" {
		return 1, fmt.Errorf("cannot remove managed model files while an adopted external server is active")
	}
	if st.State == "running-managed" {
		if s := engine.ReadState(); s != nil && s.Alias == alias {
			return 1, fmt.Errorf("cannot remove %s while it is active", alias)
		}
	}
	if !yes {
		if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
			return 1, fmt.Errorf("model removal requires --yes when input is not a terminal")
		}
		fmt.Printf("Remove %s (%s)? [y/N] ", alias, formatBytes(entry.SizeBytes))
		ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if !regexp.MustCompile(`(?i)^y(es)?$`).MatchString(strings.TrimSpace(ans)) {
			return 1, fmt.Errorf("model removal cancelled")
		}
	}
	freed, err := m.RemoveModel(alias)
	if err != nil {
		return 1, err
	}
	fmt.Printf("removed %s (%s)\n", alias, formatBytes(freed))
	return 0, nil
}
