package satellite

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"github.com/container-registry/harbor-satellite/internal/logger"
	"github.com/container-registry/harbor-satellite/internal/state"
	"github.com/container-registry/harbor-satellite/pkg/config"
)

// Bootstrap initializes the satellite state from a local artifact (e.g., Zarf package)
func Bootstrap(artifactPath string) error {
	ctx := context.Background()
	// Initialize basic logger using internal logger package
	ctx, log := logger.InitLogger(ctx, "info", false, nil)

	log.Info().Str("artifact", artifactPath).Msg("Starting bootstrap process")

	cfg, err := loadConfig(config.DefaultConfigPath)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to load config, falling back to defaults")
		cfg = &config.Config{}
	}

	zotRoot := "./zot"
	if cfg.ZotConfigRaw != nil {
		var zotCfg map[string]interface{}
		if err := json.Unmarshal(cfg.ZotConfigRaw, &zotCfg); err == nil {
			if storage, ok := zotCfg["storage"].(map[string]interface{}); ok {
				if root, ok := storage["rootDirectory"].(string); ok {
					zotRoot = root
				}
			}
		}
	}
	
	log.Info().Str("zot_root", zotRoot).Msg("Using Zot root directory")

	artifacts, err := state.ImportZarf(ctx, artifactPath, zotRoot)
	if err != nil {
		return fmt.Errorf("failed to import zarf package: %w", err)
	}

	stateArtifactRepo := "satellite-state"
	stateArtifactTag := "latest"
	
	newState := state.State{
		Registry:  "localhost:8585",
		Artifacts: convertToArtifacts(artifacts),
	}
	
	if err := state.CreateStateArtifact(ctx, zotRoot, stateArtifactRepo, stateArtifactTag, &newState); err != nil {
		return fmt.Errorf("failed to create state artifact: %w", err)
	}

	log.Info().Msgf("Bootstrap complete! Please configure your satellite to use the state: http://localhost:8585/%s:%s", stateArtifactRepo, stateArtifactTag)
	return nil
}

func loadConfig(path string) (*config.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg config.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func convertToArtifacts(readers []state.ArtifactReader) []state.Artifact {
	var artifacts []state.Artifact
	for _, r := range readers {
		artifacts = append(artifacts, state.Artifact{
			Name:       r.GetName(),
			Repository: r.GetRepository(),
			Tags:       r.GetTags(),
			Digest:     r.GetDigest(),
			Type:       r.GetType(),
			Deleted:    r.IsDeleted(),
		})
	}
	return artifacts
}
