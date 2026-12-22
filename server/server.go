package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tessellated-io/fractal/core/log"
	"github.com/tessellated-io/pickaxe/slicesx"
)

/** Constants */

const apiVersion = "v1"

const (
	chainsNamespace     = "chains"
	validatorsNamespace = "validators"
)

const allChainsEndpoint = "all"

const (
	chainByIDEndpoint = "id"
	chainFileName     = "chain.json"
)

const (
	healthyStatus   = "HEALTHY"
	unhealthyStatus = "UNHEALTHY"
)

/** Type and constructor */

type Server struct {
	logger                     *log.Logger
	chainRegistryDirectory     string
	validatorRegistryDirectory string

	// Maps chain ids (ex. "cosmoshub-4") to chain registry directory names (ex. "cosmoshub")
	chainIDCache map[string]string
}

// chainInfo models the fields of a chain registry chain.json that the server reads.
type chainInfo struct {
	ChainID string `json:"chain_id"`
}

func NewServer(chainRegistryDirectory, validatorRegistryDirectory string, logger *log.Logger) (*Server, error) {
	// Remove trailing / on inputs, which mess up the all chains helper
	normalizedChainRegistryDirectory := chainRegistryDirectory
	if strings.HasSuffix(chainRegistryDirectory, "/") {
		normalizedChainRegistryDirectory = filepath.Dir(chainRegistryDirectory)
	}
	normalizedValidatorRegistryDirectory := validatorRegistryDirectory
	if strings.HasSuffix(validatorRegistryDirectory, "/") {
		normalizedValidatorRegistryDirectory = filepath.Dir(validatorRegistryDirectory)
	}

	// Registry data only changes across server restarts, so the cache is built once and never invalidated
	chainIDCache, err := buildChainIDCache(normalizedChainRegistryDirectory, logger)
	if err != nil {
		return nil, err
	}

	return &Server{
		chainRegistryDirectory:     normalizedChainRegistryDirectory,
		validatorRegistryDirectory: normalizedValidatorRegistryDirectory,
		chainIDCache:               chainIDCache,
		logger:                     logger,
	}, nil
}

// buildChainIDCache maps chain ids to chain registry directory names. Testnet chains are excluded, matching
// the behavior of the all chains endpoint.
func buildChainIDCache(chainRegistryDirectory string, logger *log.Logger) (map[string]string, error) {
	cache := make(map[string]string)

	directoryEntries, err := os.ReadDir(chainRegistryDirectory)
	if err != nil {
		return nil, err
	}

	for _, directoryEntry := range directoryEntries {
		if !directoryEntry.IsDir() {
			continue
		}

		chainName := directoryEntry.Name()
		isHidden := strings.HasPrefix(chainName, ".")
		isMetadata := strings.HasPrefix(chainName, "_")
		isTestnet := strings.EqualFold("testnets", chainName)
		if isHidden || isMetadata || isTestnet {
			continue
		}

		chainFile := filepath.Join(chainRegistryDirectory, chainName, chainFileName)
		chainFileContents, err := os.ReadFile(chainFile)
		if err != nil {
			logger.Warn("excluding chain with unreadable chain.json from chain id cache", "chain", chainName, "error", err)
			continue
		}

		chainData := &chainInfo{}
		err = json.Unmarshal(chainFileContents, chainData)
		if err != nil {
			logger.Warn("excluding chain with malformed chain.json from chain id cache", "chain", chainName, "error", err)
			continue
		}

		if chainData.ChainID == "" {
			logger.Warn("excluding chain with missing chain_id from chain id cache", "chain", chainName)
			continue
		}

		cache[chainData.ChainID] = chainName
	}

	logger.Debug("built chain id cache", "num_chains", len(cache))
	return cache, nil
}

/** Public API */

func (s *Server) Start(port int) error {
	s.logger.Debug("starting to serve static content",
		"chain_registry_directory", s.chainRegistryDirectory,
		"validator_registry_directory", s.validatorRegistryDirectory,
		"port", port,
	)

	versionedChainsNamespace := fmt.Sprintf("/%s/%s", apiVersion, chainsNamespace)
	versionedValidatorsNamespace := fmt.Sprintf("/%s/%s", apiVersion, validatorsNamespace)

	// Static content hosting for chains and validator registry
	chainRegistryFileServer := http.FileServer(http.Dir(s.chainRegistryDirectory))
	http.Handle(versionedChainsNamespace, http.StripPrefix(versionedChainsNamespace, chainRegistryFileServer))
	http.Handle(fmt.Sprintf("%s/", versionedChainsNamespace), http.StripPrefix(fmt.Sprintf("%s/", versionedChainsNamespace), chainRegistryFileServer))
	s.logger.Debug("hosting chain registry", "endpoint", versionedChainsNamespace)

	validatorRegistryFileServer := http.FileServer(http.Dir(s.validatorRegistryDirectory))
	http.Handle(versionedValidatorsNamespace, http.StripPrefix(versionedValidatorsNamespace, validatorRegistryFileServer))
	http.Handle(fmt.Sprintf("%s/", versionedValidatorsNamespace), http.StripPrefix(fmt.Sprintf("%s/", versionedValidatorsNamespace), validatorRegistryFileServer))
	s.logger.Debug("hosting validator registry", "endpoint", versionedValidatorsNamespace)

	// Convenience endpoints
	versionedAllChainsEndpoint := fmt.Sprintf("/%s/%s/%s", apiVersion, chainsNamespace, allChainsEndpoint)
	http.HandleFunc(versionedAllChainsEndpoint, s.allChains)
	http.HandleFunc(fmt.Sprintf("%s/", versionedAllChainsEndpoint), s.allChains)
	s.logger.Debug("hosting all chains helper", "endpoint", versionedAllChainsEndpoint)

	versionedChainByIDEndpoint := fmt.Sprintf("/%s/%s/%s", apiVersion, chainsNamespace, chainByIDEndpoint)
	http.HandleFunc(versionedChainByIDEndpoint, s.chainByID)
	http.HandleFunc(fmt.Sprintf("%s/", versionedChainByIDEndpoint), s.chainByID)
	s.logger.Debug("hosting chain by id helper", "endpoint", versionedChainByIDEndpoint)

	// Health endpoint
	versionedHealthEndpoint := fmt.Sprintf("/%s/health", apiVersion)
	http.HandleFunc(versionedHealthEndpoint, s.health)
	http.HandleFunc(fmt.Sprintf("%s/", versionedHealthEndpoint), s.health)
	s.logger.Debug("hosting health helper", "endpoint", versionedHealthEndpoint)

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		ReadHeaderTimeout: 3 * time.Second,
	}

	err := server.ListenAndServe()
	s.logger.Info("🔌 Planetarium server terminated")
	if err != nil {
		return err
	}

	return nil
}

/** Handlers */

func (s *Server) allChains(w http.ResponseWriter, req *http.Request) {
	requestMethod := "all_chains"
	logger := s.logger.With("method", requestMethod)
	logger.Info("💻 handling request")

	// Walk through all files/folders in the root, looking for folders
	folders := []string{}
	err := filepath.WalkDir(s.chainRegistryDirectory, func(path string, directoryEntry fs.DirEntry, err error) error {
		logger := logger.With("item", directoryEntry.Name())
		logger.Debug("examining item")

		if err != nil {
			logger.Error("error examining item", "error", err)
			return err
		}

		// Do not process containing directory
		if directoryEntry.IsDir() && path == s.chainRegistryDirectory {
			logger.Debug("skipping processing of chain-registry root directory", "path", path)
			return nil
		}

		// Skip subdirectories
		if directoryEntry.IsDir() && filepath.Dir(path) != s.chainRegistryDirectory {
			logger.Debug("skipping subdirectory", "path", path)
			return filepath.SkipDir
		}

		if directoryEntry.IsDir() {
			logger.Debug("noting item as a directory")
			folders = append(folders, directoryEntry.Name())
		}
		logger.Debug("item is not a directory")
		return nil
	})
	if err != nil {
		logger.Error("🚨 error traversing directories while handling request", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Filter out folders that are special or metadata
	chains := slicesx.Filter(folders, func(input string) bool {
		isHidden := strings.HasPrefix(input, ".")
		isMetadata := strings.HasPrefix(input, "_")
		isTestnet := strings.EqualFold("testnets", input)

		return !isHidden && !isMetadata && !isTestnet
	})

	// Serialize to json
	w.Header().Set("Content-Type", "application/json")
	err = json.NewEncoder(w).Encode(chains)
	if err != nil {
		logger.Error("🚨 error serializing json while handling request", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	logger.Info("💡 successfully handled request")
}

func (s *Server) chainByID(w http.ResponseWriter, req *http.Request) {
	requestMethod := "chain_by_id"
	logger := s.logger.With("method", requestMethod)
	logger.Info("💻 handling request")

	// Requests are formatted as /v1/chains/id/<chain-id>[/<file>], where <file> defaults to chain.json
	prefix := fmt.Sprintf("/%s/%s/%s", apiVersion, chainsNamespace, chainByIDEndpoint)
	requestPath := strings.Trim(strings.TrimPrefix(req.URL.Path, prefix), "/")
	chainID, filePath, hasFilePath := strings.Cut(requestPath, "/")
	if !hasFilePath || filePath == "" {
		filePath = chainFileName
	}

	if chainID == "" {
		logger.Info("request is missing a chain id")
		http.Error(w, "missing chain id", http.StatusBadRequest)
		return
	}

	chainName, found := s.chainIDCache[chainID]
	if !found {
		logger.Info("no chain found for requested chain id", "chain_id", chainID)
		http.NotFound(w, req)
		return
	}

	// filePath comes from the request. Escape it so it can only ever name a file under the chain's directory; segment separators are
	// restored after escaping.
	escapedFilePath := strings.ReplaceAll(url.PathEscape(filePath), "%2F", "/")
	redirectPath := fmt.Sprintf("/%s/%s/%s/%s", apiVersion, chainsNamespace, chainName, escapedFilePath)
	http.Redirect(w, req, redirectPath, http.StatusFound)

	logger.Info("💡 successfully handled request")
}

func (s *Server) health(w http.ResponseWriter, req *http.Request) {
	requestMethod := "health"
	logger := s.logger.With("method", requestMethod)
	logger.Info("💻 handling request")

	healthStatus := healthyStatus

	// Determine age of git commits
	chainAgeCmd := exec.Command("git", "log", "-1", "--format=%ct")
	chainAgeCmd.Dir = s.chainRegistryDirectory
	chainRegistryAge, err := chainAgeCmd.Output()
	if err != nil {
		logger.Error("error retrieving git commit age for chain registry", "error", err)
		chainRegistryAge = []byte("")
		healthStatus = unhealthyStatus
	}

	validatorAge := exec.Command("git", "log", "-1", "--format=%ct")
	validatorAge.Dir = s.validatorRegistryDirectory
	validatorRegistryAge, err := validatorAge.Output()
	if err != nil {
		logger.Error("error retrieving git commit age for validator registry", "error", err)
		validatorRegistryAge = []byte("")
		healthStatus = unhealthyStatus
	}

	// Determine git commit
	chainCommitCmd := exec.Command("git", "rev-parse", "HEAD")
	chainCommitCmd.Dir = s.chainRegistryDirectory
	chainRegistryCommit, err := chainCommitCmd.Output()
	if err != nil {
		logger.Error("error retrieving git commit for chain registry", "error", err)
		chainRegistryCommit = []byte("")
		healthStatus = unhealthyStatus
	}

	validatorCommitCmd := exec.Command("git", "rev-parse", "HEAD")
	validatorCommitCmd.Dir = s.validatorRegistryDirectory
	validatorRegistryCommit, err := validatorCommitCmd.Output()
	if err != nil {
		logger.Error("error retrieving git commit for validator registry", "error", err)
		validatorRegistryCommit = []byte("")
		healthStatus = unhealthyStatus
	}

	// Write response
	w.Header().Set("Content-Type", "application/json")

	if healthStatus == healthyStatus {
		w.WriteHeader(http.StatusOK) // http.StatusOK equals 200
	} else {
		w.WriteHeader(http.StatusInternalServerError)
	}

	response := map[string]string{
		"status":                    healthStatus,
		"chain_registry_commit":     strings.TrimSpace(string(chainRegistryCommit)),
		"validator_registry_commit": strings.TrimSpace(string(validatorRegistryCommit)),
		"chain_registry_age":        strings.TrimSpace(string(chainRegistryAge)),
		"validator_registry_age":    strings.TrimSpace(string(validatorRegistryAge)),
	}

	// Serialize to json
	err = json.NewEncoder(w).Encode(response)
	if err != nil {
		logger.Error("🚨 error serializing json while handling request", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	logger.Info("💡 successfully handled request")
}
