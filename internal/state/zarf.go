package state

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/container-registry/harbor-satellite/internal/logger"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/zstd"
	"gopkg.in/yaml.v3"
)

type ZarfManifest struct {
	Kind string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Components []struct {
		Name string `yaml:"name"`
		Images []string `yaml:"images"`
	} `yaml:"components"`
}

// ImportZarf extracts a Zarf package and imports images to the local registry storage
func ImportZarf(ctx context.Context, packagePath string, zotRootDir string) ([]ArtifactReader, error) {
	log := logger.FromContext(ctx)
	log.Info().Str("package", packagePath).Msg("Starting Zarf package import")

	tempDir, err := os.MkdirTemp("", "zarf-import")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tempDir)

	if err := extractZarf(packagePath, tempDir); err != nil {
		return nil, fmt.Errorf("failed to extract zarf package: %w", err)
	}

	yamlBytes, err := os.ReadFile(filepath.Join(tempDir, "zarf.yaml"))
	if err != nil {
		return nil, fmt.Errorf("failed to read zarf.yaml: %w", err)
	}
	var manifest ZarfManifest
	if err := yaml.Unmarshal(yamlBytes, &manifest); err != nil {
		return nil, fmt.Errorf("failed to parse zarf.yaml: %w", err)
	}

	imagesDir := filepath.Join(tempDir, "images")
	l, err := layout.FromPath(imagesDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open zarf images layout: %w", err)
	}
	index, err := l.ImageIndex()
	if err != nil {
		return nil, fmt.Errorf("failed to open images index: %w", err)
	}
	indexManifest, err := index.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("failed to read index manifest: %w", err)
	}

	var artifacts []ArtifactReader
	// Zarf typically puts images in the OCI layout in the same order as they appear in the components? 
	// Or it uses annotations.
	// For this implementation, we will iterate the components' images, and try to find them.
	// Since Zarf images are just strings (urls), we treat them as the repository/tag we want to push to Zot.
	// The problem: The OCI layout in `images/` doesn't strictly link the string in `zarf.yaml` to the digest in `index.json` unless annotations are used.
	// Zarf uses `org.opencontainers.image.base.name` annotation usually.
	
	for _, desc := range indexManifest.Manifests {
		ref := desc.Annotations["org.opencontainers.image.base.name"]
		if ref == "" {
			log.Warn().Str("digest", desc.Digest.String()).Msg("Image in zarf package missing base name annotation, skipping")
			continue
		}

		parsedRef, err := name.ParseReference(ref)
		if err != nil {
			log.Warn().Str("ref", ref).Err(err).Msg("Failed to parse image reference")
			continue
		}
		
		repo := parsedRef.Context().RepositoryStr()
		tag := parsedRef.Identifier()

		destRepoPath := filepath.Join(zotRootDir, repo)
		
		img, err := index.Image(desc.Digest)
		if err != nil {
			log.Error().Err(err).Msg("Failed to read image from layout")
			continue
		}

		if err := os.MkdirAll(destRepoPath, 0755); err != nil {
			return nil, err
		}
		destLayout, err := layout.Write(destRepoPath, empty.Index)
		if err != nil {
			destLayout, err = layout.FromPath(destRepoPath)
			if err != nil {
				return nil, fmt.Errorf("failed to init dest layout at %s: %w", destRepoPath, err)
			}
		}

		if err := destLayout.AppendImage(img, layout.WithAnnotations(map[string]string{
			"org.opencontainers.image.ref.name": tag,
		})); err != nil {
			return nil, fmt.Errorf("failed to append image to %s: %w", destRepoPath, err)
		}
		
		log.Info().Str("repo", repo).Str("tag", tag).Msg("Imported image")
		
		artifacts = append(artifacts, NewArtifact(false, repo, []string{tag}, desc.Digest.String(), "docker"))
	}

	return artifacts, nil
}

func extractZarf(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	decoder, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer decoder.Close()

	tr := tar.NewReader(decoder)

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		target := filepath.Join(dst, header.Name)

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			outFile, err := os.Create(target)
			if err != nil {
				return err
			}
			if _, err := io.Copy(outFile, tr); err != nil {
				outFile.Close()
				return err
			}
			outFile.Close()
		}
	}
	return nil
}

// CreateStateArtifact creates an OCI artifact containing the state JSON and writes it to Zot storage
func CreateStateArtifact(ctx context.Context, zotRoot, repo, tag string, state interface{}) error {
	stateBytes, err := json.Marshal(state)
	if err != nil {
		return err
	}

	layer := static.NewLayer(stateBytes, types.MediaType("application/json"))
	
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		return err
	}
	
	destRepoPath := filepath.Join(zotRoot, repo)
	if err := os.MkdirAll(destRepoPath, 0755); err != nil {
		return err
	}
	
	destLayout, err := layout.Write(destRepoPath, empty.Index)
	if err != nil {
		destLayout, err = layout.FromPath(destRepoPath)
		if err != nil {
			return fmt.Errorf("failed to open/create layout at %s: %w", destRepoPath, err)
		}
	}

	if err := destLayout.AppendImage(img, layout.WithAnnotations(map[string]string{
		"org.opencontainers.image.ref.name": tag,
	})); err != nil {
		return fmt.Errorf("failed to write state artifact: %w", err)
	}
	
	return nil
}
