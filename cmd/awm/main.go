package main

import (
	"os"

	"github.com/Q561608501/aw-mover/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
