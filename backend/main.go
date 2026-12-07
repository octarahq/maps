package main

import (
	"maps/backend/cmd"
	"maps/backend/internal/api"
	"maps/backend/internal/engine"
	"os"
	"slices"
)

func main() {
	if len(os.Args) > 1 {
		if os.Args[1] == "dataget" {
			cmd.RunFetchData()
			if !slices.Contains(os.Args[1:], "--skip-fetch") {
				_ = os.RemoveAll("data/raw")
			}
			return
		}
	}
	e := engine.StartEngine()

	api.StartApi(e)
}
