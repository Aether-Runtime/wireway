package main

import (
	"os"

	"wireway/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
