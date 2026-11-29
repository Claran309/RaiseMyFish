package main

import (
	"os"

	"RaiseMyFish/internal/app"
)

var version = "dev"

func main() {
	os.Exit(app.Main(os.Args[1:], version))
}
