package term

import (
	"os"
	"strconv"
)

func envColumns() int {
	n, _ := strconv.Atoi(os.Getenv("COLUMNS"))
	return n
}
