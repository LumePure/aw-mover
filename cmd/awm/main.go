package main

import (
	"os"

	"github.com/LumePure/aw-mover/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
