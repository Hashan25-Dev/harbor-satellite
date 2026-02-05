package state

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/container-registry/harbor-satellite/internal/logger"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
)

func TestImportZarf(t *testing.T) {
	// Setup temporary directory for test context
	tempDir, err := os.MkdirTemp("", "zarf-test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	ctx := context.Background()
	ctx, _ = logger.InitLogger(ctx, "debug", false, nil)

	// Create mock Zarf package
	zarfPkgPath := filepath.Join(tempDir, "test.tar.zst")
	if err := createMockZarfPackage(zarfPkgPath); err != nil {
		t.Fatalf("failed to create mock zarf package: %v", err)
	}

	// Prepare Zot root
	zotRoot := filepath.Join(tempDir, "zot")

	// Execute ImportZarf
	artifacts, err := ImportZarf(ctx, zarfPkgPath, zotRoot)
	assert.NoError(t, err)
	assert.NotEmpty(t, artifacts)
	assert.Equal(t, "library/alpine", artifacts[0].GetRepository())
	assert.Equal(t, "latest", artifacts[0].GetTags()[0])

	// Verify file existence in Zot root
	expectedPath := filepath.Join(zotRoot, "library/alpine", "index.json")
	if _, err := os.Stat(expectedPath); os.IsNotExist(err) {
		t.Errorf("expected imported image at %s, but not found", expectedPath)
	}
}

func createMockZarfPackage(path string) error {
	// This function mimics the logic used in the verification script
	workDir, err := os.MkdirTemp("", "zarf-gen-test")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)

	// 1. zarf.yaml
	zarfYaml := `
kind: ZarfPackageConfig
metadata:
  name: test-package
components:
  - name: test-component
    images:
      - "docker.io/library/alpine:latest"
`
	if err := os.WriteFile(filepath.Join(workDir, "zarf.yaml"), []byte(zarfYaml), 0644); err != nil {
		return err
	}

	// 2. images layout
	imagesDir := filepath.Join(workDir, "images")
	if err := os.MkdirAll(imagesDir, 0755); err != nil {
		return err
	}
	l, err := layout.Write(imagesDir, empty.Index)
	if err != nil {
		return err
	}

	layer := static.NewLayer([]byte("dummy content"), types.MediaType("application/vnd.oci.image.layer.v1.tar"))
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		return err
	}

	if err := l.AppendImage(img, layout.WithAnnotations(map[string]string{
		"org.opencontainers.image.base.name": "docker.io/library/alpine:latest",
		"org.opencontainers.image.ref.name": "latest",
	})); err != nil {
		return err
	}

	// 3. Compress
	outFile, err := os.Create(path)
	if err != nil {
		return err
	}
	defer outFile.Close()

	enc, err := zstd.NewWriter(outFile)
	if err != nil {
		return err
	}
	defer enc.Close()

	tw := tar.NewWriter(enc)
	defer tw.Close()

	return filepath.Walk(workDir, func(file string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(fi, file)
		if err != nil {
			return err
		}
		relPath, err := filepath.Rel(workDir, file)
		if err != nil {
			return err
		}
		if relPath == "." {
			return nil
		}
		header.Name = relPath
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if !fi.IsDir() {
			data, err := os.Open(file)
			if err != nil {
				return err
			}
			defer data.Close()
			io.Copy(tw, data)
		}
		return nil
	})
}
