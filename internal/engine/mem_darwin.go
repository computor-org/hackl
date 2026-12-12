package engine

import (
	"regexp"
	"strconv"
	"strings"
)

var vmStatLine = regexp.MustCompile(`Pages (free|inactive|speculative):\s+(\d+)`)

func memory() (total, free uint64) {
	if out, ok := output("sysctl", "-n", "hw.memsize"); ok {
		total, _ = strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	}
	out, ok := output("vm_stat")
	if !ok {
		return total, 0
	}
	page := uint64(16384)
	if m := regexp.MustCompile(`page size of (\d+) bytes`).FindStringSubmatch(out); m != nil {
		page, _ = strconv.ParseUint(m[1], 10, 64)
	}
	for _, m := range vmStatLine.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.ParseUint(m[2], 10, 64)
		free += n * page
	}
	return total, free
}
