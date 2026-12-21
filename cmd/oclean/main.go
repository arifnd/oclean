package main

import (
	"context"
	"os"

	"oclean/internal/oclean"
)

func main() {
	os.Exit(oclean.Main(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
