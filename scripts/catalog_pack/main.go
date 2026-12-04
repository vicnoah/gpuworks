// catalog-pack builds and checks importable inference catalog archives using
// the same parser and packer as the GPUWorks server.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gpuworks.ai/gpuworks/internal/server/inferencecatalog"
)

func main() {
	source := flag.String("source", "", "source catalog directory")
	out := flag.String("out", "", "output .tar.gz path")
	publishedAt := flag.String("published-at", "", "RFC3339 publication time")
	check := flag.String("check", "", "check an existing .tar.gz archive")
	flag.Parse()
	if err := run(*source, *out, *publishedAt, *check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(source, out, publishedAt, check string) error {
	if check != "" {
		if source != "" || out != "" || publishedAt != "" {
			return errors.New("-check cannot be combined with build options")
		}
		return checkArchive(check)
	}
	if source == "" || out == "" || publishedAt == "" {
		return errors.New("building requires -source, -out and -published-at")
	}
	date, err := time.Parse(time.RFC3339, publishedAt)
	if err != nil {
		return fmt.Errorf("parse -published-at: %w", err)
	}
	manifest, err := inferencecatalog.BuildSeedManifest(os.DirFS(source), date)
	if err != nil {
		return fmt.Errorf("build manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(source, "manifest.yaml"), manifest, 0o644); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(out), ".catalog-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := inferencecatalog.PackPackage(temp, os.DirFS(source)); err != nil {
		temp.Close()
		return fmt.Errorf("pack catalog: %w", err)
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := checkArchive(temp.Name()); err != nil {
		return fmt.Errorf("check generated archive: %w", err)
	}
	return os.Rename(temp.Name(), out)
}

func checkArchive(path string) error {
	archive, err := os.Open(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	if _, err := inferencecatalog.ReadPackageArchive(archive); err != nil {
		return fmt.Errorf("invalid import package: %w", err)
	}
	return nil
}
