package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/computor-org/hackl/internal/engine"
)

// Doctor reports what the engine sees and would do on this machine.
func Doctor(a Args) (int, error) {
	m := &engine.Manager{}
	d := m.Doctor(context.Background())
	if a.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(d)
	}
	p := d.Probe
	machine := fmt.Sprintf("%s %s, %d CPUs, %.0f GiB RAM", p.OS, p.Arch, p.CPUs, p.TotalRAMGB)
	if p.GPUName != "" {
		machine += ", " + p.GPUName
	}
	if p.OSVersion != "" {
		machine += ", macOS " + p.OSVersion
	}
	fmt.Println("machine:     " + machine)
	rec := d.Recommendation.Primary
	fmt.Printf("recommended: %s via %s. %s\n", rec.Alias, m.RuntimeFor(rec), d.Recommendation.Reason)
	if selected := m.Config().Model; selected != "" && selected != rec.Alias {
		if model, ok := engine.FindModel(selected); ok {
			fmt.Printf("selected:    %s via %s\n", selected, m.RuntimeFor(model))
		}
	}
	var installed []string
	for _, e := range d.Models {
		if e.Present {
			installed = append(installed, e.Alias)
		}
	}
	if len(installed) == 0 {
		installed = []string{"none"}
	}
	fmt.Println("installed:   " + strings.Join(installed, ", "))
	server := "llama.cpp not installed (downloaded by `hackl models install`)"
	if d.ServerFound {
		server = "llama.cpp found (" + d.ServerSource + ")"
	}
	fmt.Println("binaries:    " + server)
	switch d.Status.State {
	case "stopped":
		fmt.Println("server:      none running")
	default:
		model := d.Status.Model
		if model == "" {
			model = "not listed (the server may need an API key)"
		}
		fmt.Printf("server:      %s at %s, model %s\n", d.Status.State, d.Status.Endpoint, model)
	}
	for _, n := range d.Notes {
		fmt.Println("note:        " + n)
	}
	return 0, nil
}
