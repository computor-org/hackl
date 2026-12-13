package cli

import (
	"context"
	"fmt"

	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/update"
)

// Update installs the newest release over a binary from the install script.
func Update() (int, error) {
	u := update.New(app.Version)
	if !u.Managed() {
		return 1, fmt.Errorf("%s was not installed by the install script, which uses %s, so update it the way it was installed", u.Exe, update.Target())
	}
	v, err := u.Run(context.Background())
	if err != nil {
		return 1, err
	}
	if v == "" {
		fmt.Printf("hackl %s is the newest release\n", app.Version)
	} else {
		fmt.Printf("hackl updated from %s to %s\n", app.Version, v)
	}
	return 0, nil
}
