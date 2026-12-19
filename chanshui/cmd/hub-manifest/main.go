package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const stagedBinary = ".artifacts/build.next/transithub-chanshui"

func main() {
	if err := writeManifest(os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "检测构建失败：%v\n", err)
		os.Exit(1)
	}
}

func writeManifest(out io.Writer) error {
	if err := normalizeStagedBinary(); err != nil {
		return err
	}
	version := ""
	if raw, err := os.ReadFile("UPSTREAM_VERSION"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "tag="); ok {
				version = v
			}
		}
	}
	return json.NewEncoder(out).Encode(map[string]string{"format": "author", "version": version})
}

// Installed maintenance scripts call this command after compiling and before publishing.
func normalizeStagedBinary() error {
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(stagedBinary)
	if errors.Is(err, os.ErrNotExist) {
		return nil // Also allow printing the manifest outside a staged build.
	}
	if err != nil {
		return err
	}
	mode := info.Mode()
	if !mode.IsRegular() {
		return fmt.Errorf("暂存的检测程序 %s 不是普通文件", stagedBinary)
	}
	if mode&0o002 == 0 {
		return nil
	}
	return root.Chmod(stagedBinary, mode&^0o002)
}
