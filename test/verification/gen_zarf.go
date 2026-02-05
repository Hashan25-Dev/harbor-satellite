package main

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/zstd"
)

func main() {
	if err := run(); err != nil {
		fmt.Printf("Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	workDir, err := os.MkdirTemp("", "zarf-gen")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)

	// 1. Create zarf.yaml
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

	// 2. Create images OCI layout
	imagesDir := filepath.Join(workDir, "images")
	if err := os.MkdirAll(imagesDir, 0755); err != nil {
		return err
	}
	
	l, err := layout.Write(imagesDir, empty.Index)
	if err != nil {
		return err
	}

	// Create a dummy image
	layer := static.NewLayer([]byte("dummy content"), types.MediaType("application/vnd.oci.image.layer.v1.tar"))
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		return err
	}

	// Append to layout with annotation expected by our import logic
	if err := l.AppendImage(img, layout.WithAnnotations(map[string]string{
		"org.opencontainers.image.base.name": "docker.io/library/alpine:latest",
		"org.opencontainers.image.ref.name": "latest",
	})); err != nil {
		return err
	}

	// 3. Compress to .tar.zst
	outFile, err := os.Create("mock_zarf.tar.zst")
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
			if _, err := io.Copy(tw, data); err != nil {
				return err
			}
		}
		return nil
	})
}
