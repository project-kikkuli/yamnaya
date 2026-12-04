package cli

import (
	_ "embed"
	"os"
)

// csSource is the cs session porter ym ports conversations between harnesses with, so every host ym runs on has it.
//
//go:embed cs.py
var csSource []byte

// csCode is the porter ym runs: YAMNAYA_CS_BIN's when set, else its own copy.
func csCode() ([]byte, error) {
	if bin := os.Getenv("YAMNAYA_CS_BIN"); bin != "" {
		return os.ReadFile(bin)
	}
	return csSource, nil
}
