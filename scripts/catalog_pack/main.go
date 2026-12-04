// catalog-pack builds and checks inference catalog archives using the same
// parsers and packer as the GPUWorks server.
package main

import (
	"encoding/json"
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
	checkOfficial := flag.String("check-official", "", "check an official .tar.gz archive with the tolerant parser")
	flag.Parse()
	if err := run(*source, *out, *publishedAt, *check, *checkOfficial); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(source, out, publishedAt, check, checkOfficial string) error {
	if checkOfficial != "" {
		if source != "" || out != "" || publishedAt != "" || check != "" {
			return errors.New("-check-official cannot be combined with other options")
		}
		return checkOfficialArchive(checkOfficial)
	}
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

func checkOfficialArchive(path string) error {
	archive, err := os.Open(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	_, skipped, err := inferencecatalog.ReadPackageArchiveTolerant(archive)
	if err != nil {
		return fmt.Errorf("invalid official package: %w", err)
	}
	return json.NewEncoder(os.Stdout).Encode(skipped)
}
