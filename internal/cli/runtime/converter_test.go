package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bornholm/amoxtli/convert/native"
	"github.com/bornholm/amoxtli/internal/cli/config"
)

func TestNativeConverterComesLast(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)

	extensions := func(cfg *config.Config) []string {
		t.Helper()
		converter, err := newFileConverter(context.Background(), cfg, nil, nil)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if converter == nil {
			return nil
		}
		return converter.SupportedExtensions()
	}

	want := native.NewConverter().SupportedExtensions()
	if got := extensions(config.Default()); !slices.Equal(got, want) {
		t.Errorf("without any binary: got %v, want %v", got, want)
	}

	disabled := config.Default()
	disabled.Converter.Native.Enabled = config.ToggleFalse
	if got := extensions(disabled); got != nil {
		t.Errorf("disabled: got %v", got)
	}

	for _, name := range []string{"pandoc", "libreoffice"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := extensions(config.Default())
	if len(got) <= len(want) || !slices.Equal(got[len(got)-len(want):], want) {
		t.Errorf("with pandoc and LibreOffice: got %v, want %v at the end", got, want)
	}
}
