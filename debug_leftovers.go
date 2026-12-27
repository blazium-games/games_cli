package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxLeftoversNamed = 3

// debugLeftover tells whether a build file is debug information that players do
// not need: a native .pdb, or anything in the folder that Unity itself names
// <game>_BackUpThisFolder_ButDontShipItWithYourGame. The small portable .pdb
// files of C# are left alone, because a C# export has them on purpose.
func debugLeftover(p string) bool {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	for _, dir := range strings.Split(filepath.ToSlash(filepath.Dir(abs)), "/") {
		if strings.Contains(strings.ToLower(dir), "_backupthisfolder") {
			return true
		}
	}
	if !strings.EqualFold(filepath.Ext(p), ".pdb") {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head, err := readHead(f)
	return err == nil && debugFormat(head) == "pdb"
}

// debugLeftoverWarning is empty when there is nothing to say.
func debugLeftoverWarning(files []string) string {
	var named []string
	count := 0
	for _, p := range files {
		if !debugLeftover(p) {
			continue
		}
		if count++; count <= maxLeftoversNamed {
			named = append(named, p)
		}
	}
	if count == 0 {
		return ""
	}
	list := strings.Join(named, ", ")
	if more := count - len(named); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return "Warning: this build contains debug files that players do not need: " + list +
		". Move them out of the game's folder. \"chauffeur symbols\" uploads .pdb files for crash reports."
}
