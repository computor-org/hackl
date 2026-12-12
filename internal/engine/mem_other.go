//go:build !linux && !darwin && !windows

package engine

func memory() (total, free uint64) { return 0, 0 }
