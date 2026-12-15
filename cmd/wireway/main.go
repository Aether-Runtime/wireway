package main

import (
	"os"

	"github.com/Aether-Runtime/wireway/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
