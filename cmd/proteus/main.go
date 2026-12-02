package main

import (
	"os"

	"github.com/oneroar/proteus/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
