package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/anacrolix/torrent"
	"golang.org/x/time/rate"
)

//go:embed assets/anirium_tray.ico
var iconData []byte

var shutdownTorrentClient func()

var (
	torrentReadyMu sync.Mutex
	torrentReadyCh chan struct{}
)

func waitTorrentClientReady(ctx context.Context) bool {
	torrentReadyMu.Lock()
	ch := torrentReadyCh
	torrentReadyMu.Unlock()
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

// Injected by the release builder; installer and service share one version.
var serviceVersion = "2.5.89"
var serviceInstanceID = fmt.Sprintf("svc-%d-%d", os.Getpid(), time.Now().UnixNano())

var serviceLabelOnce sync.Once
var serviceLabel string

func visibleServiceVersion() string {
	serviceLabelOnce.Do(func() {
		serviceLabel = "v" + serviceVersion
		path, err := os.Executable()
		if err != nil {
			return
		}
		file, err := os.Open(path)
		if err != nil {
			return
		}
		defer file.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err == nil {
			serviceLabel += " • " + hex.EncodeToString(hash.Sum(nil))[:8]
		}
	})
	return serviceLabel
}

//go:embed assets/Anirium-FullVersionLogo.png
var logoData []byte

//go:embed assets/Anirium-Textlogo.png
var logoTextData []byte

type HealthResponse struct {
	PlaybackIdentityVersion int    `json:"playbackIdentityVersion"`
	Status                  string `json:"status"`
	InstanceID              string `json:"instanceId,omitempty"`
	Service                 string `json:"service"`
	Version                 string `json:"version"`
	Port                    int    `json:"port"`
	IsNative                bool   `json:"isNative"`
	Engine                  string `json:"engine"`
	LogFailures             uint64 `json:"logFailures"`
	LanIP                   string `json:"lanIp,omitempty"`
	LanURL                  string `json:"lanUrl,omitempty"`
	Locale                  string `json:"locale,omitempty"`
}

type StreamSession struct {
	ID        string    `json:"id"`
	IP        string    `json:"ip"`
	Title     string    `json:"title"`
	Magnet    string    `json:"magnet"`
	Peers     int       `json:"peers"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type StatsResponse struct {
	Peers           int             `json:"peers"`
	UploadRate      string          `json:"uploadRate"`
	DownloadRate    string          `json:"downloadRate"`
	TotalDownloaded string          `json:"totalDownloaded"`
	TotalUploaded   string          `json:"totalUploaded"`
	FairnessLimit   string          `json:"fairnessLimit"`
	ActiveMix       string          `json:"activeMix"`
	MixDuration     string          `json:"mixDuration"`
	MixQualities    []string        `json:"mixQualities"`
	MixAudios       []string        `json:"mixAudios"`
	MixSubtitles    []string        `json:"mixSubtitles"`
	ActiveLinks     []string        `json:"-"`
	ActiveTorrents  int             `json:"activeTorrents"`
	ActiveSessions  []StreamSession `json:"activeSessions"`
	Port            int             `json:"port"`
	Status          string          `json:"status"`
	Locale          string          `json:"locale,omitempty"`
	Delta           *ServiceUIDelta `json:"delta,omitempty"`
}

// Manifesto autoritativo consumido pelo Player Pro. As opções exibidas devem
// sempre ser produzidas pelo serviço, nunca inventadas pelo frontend.
type MixManifest struct {
	CatalogIdentity        *catalogPlaybackIdentity `json:"catalogIdentity,omitempty"`
	AccountPlaybackProfile *AccountPlaybackProfile  `json:"accountPlaybackProfile,omitempty"`
	WorkPlaybackProfile    *WorkPlaybackProfile     `json:"workPlaybackProfile,omitempty"`
	SkipTimes              *SkipTimes               `json:"skipTimes,omitempty"`
	ContinuousBuffer       bool                     `json:"continuousBuffer"`
	SubtitleBundleVersion  int                      `json:"subtitleBundleVersion"`
	InventoryScanning      bool                     `json:"inventoryScanning"`
	WindowOnDemand         bool                     `json:"windowOnDemand"`
	EpisodeDuration        float64                  `json:"episodeDuration"`
	CachedEnd              float64                  `json:"cachedEnd,omitempty"`
	CachedRanges           []cachedQualityRange     `json:"cachedRanges,omitempty"`
	QualityOnDemand        bool                     `json:"qualityOnDemand"`
	AudioTracks            []AudioTrack             `json:"audioTracks"`
	SubtitleTracks         []SubtitleTrack          `json:"subtitleTracks"`
	Version                int                      `json:"version"`
	Status                 string                   `json:"status"`
	ActiveLinks            int                      `json:"activeLinks"`
	Peers                  int                      `json:"peers"`
	Qualities              []string                 `json:"qualities"`
	Audios                 []string                 `json:"audios"`
	AudioChoices           []string                 `json:"audioChoices"`
	Subtitles              []string                 `json:"subtitles"`
	Variants               []MixVariant             `json:"variants"`
	BufferPercent          float64                  `json:"bufferPercent"`
	DownloadRate           string                   `json:"downloadRate"`
}

type MixVariant struct {
	Bandwidth             int64    `json:"bandwidth,omitempty"`
	ID                    string   `json:"id"`
	Quality               string   `json:"quality"`
	VideoCodec            string   `json:"videoCodec"`
	AudioLanguages        []string `json:"audioLanguages"`
	SubtitleCount         int      `json:"subtitleCount"`
	PlaylistURL           string   `json:"playlistUrl,omitempty"`
	ContinuousPlaylistURL string   `json:"continuousPlaylistUrl,omitempty"`
	TimelineStart         float64  `json:"timelineStart,omitempty"`
	Status                string   `json:"status"`
	BufferPercent         float64  `json:"bufferPercent"`
	BufferedSeconds       float64  `json:"bufferedSeconds"`
	ProcessingComplete    bool     `json:"processingComplete"`
	ProcessingFailed      bool     `json:"processingFailed"`
	PeerCount             int      `json:"peerCount"`
	SourceCount           int      `json:"sourceCount"`
}

type variantRuntime struct {
	videoSource string
	MixVariant
	Dir             string `json:"-"`
	processingError error
	provenance      []mediaSourceSpan
	muxedAudio      bool
}

type ffprobeStream struct {
	Index       int    `json:"index"`
	CodecType   string `json:"codec_type"`
	CodecName   string `json:"codec_name"`
	BitRate     string `json:"bit_rate"`
	Channels    int    `json:"channels"`
	SampleRate  string `json:"sample_rate"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	StartTime   string `json:"start_time"`
	Duration    string `json:"duration"`
	Disposition struct {
		Comment         int `json:"comment"`
		AttachedPic     int `json:"attached_pic"`
		Forced          int `json:"forced"`
		Default         int `json:"default"`
		HearingImpaired int `json:"hearing_impaired"`
	} `json:"disposition"`
	Tags struct {
		Language string `json:"language"`
		Title    string `json:"title"`
	} `json:"tags"`
}

type ffprobeOutput struct {
	Streams  []ffprobeStream  `json:"streams"`
	Chapters []ffprobeChapter `json:"chapters"`
	Format   struct {
		StartTime string `json:"start_time"`
		Duration  string `json:"duration"`
	} `json:"format"`
}

type ProviderServer struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind,omitempty"`
	ManifestURL  string   `json:"manifestUrl"`
	SearchURL    string   `json:"searchUrl"`
	Capabilities []string `json:"capabilities"`
	Enabled      bool     `json:"enabled"`
	TimeoutMS    int      `json:"timeoutMs,omitempty"`
}

type StremioBehaviorHints struct {
	Configurable          bool `json:"configurable,omitempty"`
	ConfigurationRequired bool `json:"configurationRequired,omitempty"`
}

// FlexString accepts JSON string, boolean, number, or null values and normalizes them to string
// so Stremio addon manifests with boolean/numeric config defaults decode reliably.
type FlexString string

func (f *FlexString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = ""
		return nil
	}
	var s string
	if json.Unmarshal(data, &s) == nil {
		*f = FlexString(s)
		return nil
	}
	var b bool
	if json.Unmarshal(data, &b) == nil {
		if b {
			*f = "true"
		} else {
			*f = "false"
		}
		return nil
	}
	*f = FlexString(trimmed)
	return nil
}

// FlexBool accepts JSON booleans or string/numeric truthy forms ("true", "1")
// used by third-party Stremio manifests while serializing cleanly as a boolean.
type FlexBool bool

func (f *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = false
		return nil
	}
	var b bool
	if json.Unmarshal(data, &b) == nil {
		*f = FlexBool(b)
		return nil
	}
	var s string
	if json.Unmarshal(data, &s) == nil {
		lower := strings.ToLower(strings.TrimSpace(s))
		*f = FlexBool(lower == "true" || lower == "1" || lower == "yes" || lower == "on")
		return nil
	}
	*f = FlexBool(trimmed == "1")
	return nil
}

type StremioConfigField struct {
	Key      string     `json:"key"`
	Type     string     `json:"type"`
	Title    string     `json:"title,omitempty"`
	Default  FlexString `json:"default,omitempty"`
	Options  []string   `json:"options,omitempty"`
	Required FlexBool   `json:"required,omitempty"`
}

type ProviderManifest struct {
	Resources     []json.RawMessage     `json:"resources,omitempty"`
	Types         []string              `json:"types,omitempty"`
	IDPrefixes    []string              `json:"idPrefixes,omitempty"`
	Search        MinimalProviderSearch `json:"search"`
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	Version       string                `json:"version"`
	Description   string                `json:"description,omitempty"`
	Logo          string                `json:"logo,omitempty"`
	Background    string                `json:"background,omitempty"`
	BehaviorHints StremioBehaviorHints  `json:"behaviorHints,omitempty"`
	Config        []StremioConfigField  `json:"config,omitempty"`
	Type          string                `json:"type"`
	Capabilities  []string              `json:"capabilities"`
	Endpoints     map[string]string     `json:"endpoints"`
}

type ProviderSearchResult struct {
	ID              string `json:"id"`
	Provider        string `json:"provider"`
	Title           string `json:"title"`
	Magnet          string `json:"magnet"`
	InfoHash        string `json:"infoHash"`
	Seeders         int    `json:"seeders"`
	Leechers        int    `json:"leechers"`
	Size            string `json:"size"`
	Resolution      string `json:"resolution"`
	Codec           string `json:"codec"`
	NeedsTitleMatch bool   `json:"-"`
	AudioLangHint   string `json:"-"`
}

type SiteLanguageSpec struct {
	Code            string `json:"code"`
	Label           string `json:"label,omitempty"`
	TranslatedTitle string `json:"translatedTitle,omitempty"`
}

type PlaybackPrepareRequest struct {
	WorkID                 string                  `json:"workId,omitempty"`
	EpisodeID              string                  `json:"episodeId,omitempty"`
	CatalogIdentity        catalogPlaybackIdentity `json:"-"`
	KitsuID                int                     `json:"-"`
	MALID                  int                     `json:"malId,omitempty"`
	VideoHash              string                  `json:"videoHash,omitempty"`
	VideoSize              int64                   `json:"videoSize,omitempty"`
	Filename               string                  `json:"filename,omitempty"`
	EpisodeCount           int                     `json:"episodeCount,omitempty"`
	Format                 string                  `json:"format,omitempty"`
	VideoID                string                  `json:"videoId,omitempty"`
	MediaType              string                  `json:"mediaType,omitempty"`
	AccountProviderServers []ProviderServer        `json:"-"`
	AuthorizedAddonIDs     []string                `json:"-"`
	ManifestSnapshots      *providerSnapshotStore  `json:"-"`
	Token                  string                  `json:"token"`
	DeviceID               string                  `json:"deviceId"`
	Title                  string                  `json:"title"`
	TitleEnglish           string                  `json:"titleEnglish"`
	TitleRomaji            string                  `json:"titleRomaji"`
	TitleNative            string                  `json:"titleNative,omitempty"`
	Aliases                []string                `json:"aliases,omitempty"`
	RelatedTitles          []string                `json:"-"`
	RelatedMALIDs          []int                   `json:"-"`
	Season                 int                     `json:"season"`
	Episode                int                     `json:"episode"`
	AbsoluteEpisode        int                     `json:"absoluteEpisode,omitempty"`
	MappedSeason           int                     `json:"-"`
	MappedEpisode          int                     `json:"-"`
	SeasonUnverified       bool                    `json:"-"`
	NumberingConflict      bool                    `json:"-"`
	VirtualEpisode         bool                    `json:"-"`
	VirtualEpisodeVerified bool                    `json:"-"`
	SiteLanguages          []SiteLanguageSpec      `json:"siteLanguages,omitempty"`
	ActiveLocale           string                  `json:"activeLocale,omitempty"`
	AccountPlaybackProfile AccountPlaybackProfile  `json:"-"`
	WorkPlaybackProfile    WorkPlaybackProfile     `json:"-"`
	ResumePositionSeconds  float64                 `json:"-"`
}

// Telemetria do Swarm P2P e Mix de Conteúdo do Player Pro Multi-Usuário Local
var (
	swarmMu                   sync.RWMutex
	torrentClient             *torrent.Client
	currentActiveState        string           = serviceStateIdle
	currentActiveTitle        string           = ""
	currentMixDuration        string           = serviceMixDurationCompatible
	currentMixQualities       []string         = []string{}
	currentMixAudios          []string         = []string{}
	currentMixSubs            []string         = []string{}
	activeLinks               []string                                           // Magnet/stream URLs ativos no mix
	activeSessions                             = make(map[string]*StreamSession) // Sessões ativas por IP / stream
	connectedPeers            int              = 0
	cachedActiveTorrentSwarms int              = 0
	uploadRateStr             string           = "0.0 KB/s"
	torrentUploadRateLimiter                   = rate.NewLimiter(rate.Limit(uploadBytesPerPlayerPerSec), uploadBurstPerPlayerBytes)
	downloadRateStr           string           = "0.0 KB/s"
	totalDownloadedStr        string           = "0.0 MB"
	totalUploadedStr          string           = "0.0 MB"
	fairnessLimitStr          string           = "Ativo (Fair Share P2P)"
	lastBytesWritten          int64            = 0
	lastBytesRead             int64            = 0
	observedTransferCapacity  transferCapacity // protected by swarmMu
	lastStatsCheck            time.Time
	variantMu                 sync.RWMutex
	variantRuntimes           = make(map[string]*variantRuntime)
	providerMu                sync.RWMutex
	providerServers           []ProviderServer
)

const (
	uploadBytesPerPlayerPerSec = 100 * 1024
	uploadBurstPerPlayerBytes  = 32 * 1024
)

func updateUploadRateLimit(activePlayers int) {
	if activePlayers < 1 {
		activePlayers = 1
	}
	torrentUploadRateLimiter.SetLimit(rate.Limit(activePlayers * uploadBytesPerPlayerPerSec))
	torrentUploadRateLimiter.SetBurst(activePlayers * uploadBurstPerPlayerBytes)
}

func enableCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, HEAD")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Anirium-Device, Range")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges, X-Anirium-Subtitle-Offset, X-Anirium-Subtitle-Alignment, X-Anirium-Subtitle-Partial, X-Anirium-Subtitle-Coverage-End, X-Anirium-Subtitle-Complete")
}

var globalPort int

func appendLog(msg string) {
	// Callers provide redacted fixed labels. Never log the writer's raw error
	// or fall back to an unbounded file when the managed store is unavailable.
	_ = serviceLog.append(msg)
}


func wipePreviousVersionState(currentVersion string) {
	base, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return
	}
	root := filepath.Join(base, "Anirium")
	versionFile := filepath.Join(root, "version.txt")
	if data, err := os.ReadFile(versionFile); err == nil && strings.TrimSpace(string(data)) == strings.TrimSpace(currentVersion) {
		return
	}
	_ = os.MkdirAll(root, 0o755)
	_ = os.WriteFile(versionFile, []byte(strings.TrimSpace(currentVersion)+"\n"), 0o644)
	appendLog(fmt.Sprintf("[VersionUpgrade] Versão %s registrada em %s", currentVersion, root))
}

func initTorrentClientWithOptions(options serviceStartupOptions) (*torrent.Client, error) {
	cfg := torrent.NewDefaultClientConfig()
	// Dependency diagnostics include torrent names, infohashes and peer details.
	// Keep playback status in the authenticated API, not in shared raw logs.
	cfg.Slogger = slog.New(slog.NewTextHandler(io.Discard, nil))
	var cleanupRuntimeCache func() error
	if !options.Headless {
		var cacheErr error
		if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
			wipePreviousVersionState(serviceVersion)
			cfg.DataDir, cleanupRuntimeCache, cacheErr = newPersistentTorrentCache()
		} else {
			cfg.DataDir, cleanupRuntimeCache, cacheErr = newRuntimeTorrentCache()
		}
		if cacheErr != nil {
			return nil, cacheErr
		}
		globalEpisodeRetention.initDir(cfg.DataDir)
		cacheBaseDir := filepath.Dir(cfg.DataDir)
		if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
			candidate := filepath.Join(filepath.Dir(exe), "anirium-cache")
			if mkErr := os.MkdirAll(candidate, 0o700); mkErr == nil {
				cacheBaseDir = candidate
			}
		}
		globalEpisodeStorage.init(cacheBaseDir)
		go cleanupLegacyOwnedPieceDirs(cfg.DataDir)
		go cleanupLegacyTempWindows()
	}
	cfg.Seed = true
	cfg.NoUpload = false
	cfg.DisableAggressiveUpload = false
	cfg.NoDefaultPortForwarding = true // Desabilita UPnP automático que gerava erro 500 em roteadores sem IGD
	cfg.DisablePEX = false
	globalMeshHub.attachCallbacks(&cfg.Callbacks)
	if options.Headless {
		cfg.DataDir = options.DataDir
		cfg.ListenPort = 0
	}
	if options.NoPeerDiscovery {
		cfg.NoDHT = true
		cfg.DisableTrackers = true
		cfg.DisablePEX = true
		cfg.DisableUTP = true
		cfg.DisableIPv6 = true
		cfg.ListenHost = func(string) string { return "127.0.0.1" }
	}

	// Upload rate limit: 100 KB/s por player conectado (dinâmico via updateUploadRateLimit)
	cfg.UploadRateLimiter = torrentUploadRateLimiter
	updateUploadRateLimit(globalSessionManager.ActiveCount())

	clientFactory := newManagedTorrentClient
	if !options.Headless {
		clientFactory = newBoundedRuntimeTorrentClient
	}
	cl, closeClient, err := clientFactory(cfg)
	if err != nil {
		if cleanupRuntimeCache != nil {
			_ = cleanupRuntimeCache()
		}
		return nil, err
	}
	swarmMu.Lock()
	shutdownTorrentClient = func() {
		preparePlaybackMu.Lock()
		defer preparePlaybackMu.Unlock()
		playbackShuttingDown = true
		stopPlaybackWorkers()
		closeClient()
		if cleanupRuntimeCache != nil {
			if err := cleanupRuntimeCache(); err != nil {
				appendLog("Torrent runtime cache cleanup failed")
			}
		}
	}
	swarmMu.Unlock()
	return cl, nil
}

func loadProviderServers() {
	providerMu.Lock()
	providerServers = nil
	providerMu.Unlock()
}

type serviceAuthorization struct {
	PlayerSessionID        string                 `json:"playerSessionId"`
	InstalledAddons        []accountAddon         `json:"installedAddons"`
	AccountID              string                 `json:"accountId"`
	Status                 string                 `json:"status"`
	Level                  int                    `json:"level"`
	AuthorizedAddonIDs     []string               `json:"authorizedAddonIds"`
	AccountPlaybackProfile AccountPlaybackProfile `json:"accountPlaybackProfile,omitempty"`
	SiteLanguages          []SiteLanguageSpec     `json:"siteLanguages,omitempty"`
	Reason                 string                 `json:"reason"`
}

// Safe authorization rejection exposed to the Player. Core-provided reasons
// are propagated only when they belong to the documented set; anything else
// collapses to a generic local reason so responses never echo unverified
// Core content.
type serviceAuthRejection struct {
	status int
	reason string
}

const serviceAuthReasonInvalid = "session_invalid"

var coreAuthorizationReasons = map[string]bool{
	"token_invalid":    true,
	"token_expired":    true,
	"device_mismatch":  true,
	"plus_required":    true,
	"session_revoked":  true,
	"session_mismatch": true,
	"account_mismatch": true,
	"core_unavailable": true,
}

func serviceAuthUnavailable() *serviceAuthRejection {
	return &serviceAuthRejection{status: http.StatusServiceUnavailable, reason: "core_unavailable"}
}

func safeCoreReason(reason string) string {
	if coreAuthorizationReasons[reason] {
		return reason
	}
	return ""
}

func coreReasonStatus(reason string) int {
	switch reason {
	case "device_mismatch", "plus_required", "session_mismatch", "account_mismatch":
		return http.StatusForbidden
	case "core_unavailable":
		return http.StatusServiceUnavailable
	default:
		return http.StatusUnauthorized
	}
}

// A deny body is never trusted for authorization, only for the allowlisted
// reason the Core attached to its 401/403 verdict.
func decodeCoreDenyReason(body []byte) string {
	var denial struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &denial) != nil {
		return ""
	}
	return safeCoreReason(denial.Reason)
}

func writeServiceAuthRejection(w http.ResponseWriter, rejection *serviceAuthRejection) {
	logAuthorizationDiagnostic(rejection)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rejection.status)
	json.NewEncoder(w).Encode(map[string]string{"status": "unauthorized", "reason": rejection.reason})
}

// Session credentials belong only to the configured Core endpoint. A redirect
// is not an authorization response, including redirects on the same host.
var coreAuthorizationClient = newCoreAuthorizationClient()

// validateServiceTokenDetailed validates the session with Core and preserves
// the authorization verdict: transport errors, timeouts, invalid configuration
// or unusable responses map to 503 core_unavailable, while authoritative Core
// 401/403 denials keep their allowlisted reason and status.
func validateServiceTokenUnshared(token, deviceID string) (serviceAuthorization, *serviceAuthRejection) {
	var authorization serviceAuthorization
	if token == "" || deviceID == "" {
		return authorization, &serviceAuthRejection{status: http.StatusUnauthorized, reason: "token_invalid"}
	}
	coreURL := configuredCoreURL()
	if coreURL == "" {
		return authorization, serviceAuthUnavailable()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coreURL+"/api/service/session/validate", nil)
	if err != nil {
		return authorization, serviceAuthUnavailable()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Anirium-Device", deviceID)
	req.Header.Set("Cache-Control", "no-cache, no-store")
	req.Header.Set("Pragma", "no-cache")
	var trace coreAuthorizationTrace
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace.callbacks()))
	resp, err := coreAuthorizationClient.Do(req)
	if err != nil {
		category := "transport"
		if ctx.Err() == context.DeadlineExceeded {
			category = "deadline"
		}
		appendLog(fmt.Sprintf("Core authorization unavailable pid=%d stage=request category=%s %s", os.Getpid(), category, trace.diagnostic()))
		return authorization, serviceAuthUnavailable()
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		appendLog(fmt.Sprintf("Core authorization unavailable pid=%d stage=body status=%d", os.Getpid(), resp.StatusCode))
		return authorization, serviceAuthUnavailable()
	}
	if resp.StatusCode != http.StatusOK {
		appendLog(fmt.Sprintf("Core authorization response pid=%d status=%d", os.Getpid(), resp.StatusCode))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			reason := decodeCoreDenyReason(body)
			if reason == "" {
				reason = serviceAuthReasonInvalid
			}
			status := resp.StatusCode
			if reason == "core_unavailable" {
				status = http.StatusServiceUnavailable
			}
			return authorization, &serviceAuthRejection{status: status, reason: reason}
		}
		return authorization, serviceAuthUnavailable()
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	if decoder.Decode(&authorization) != nil {
		return authorization, serviceAuthUnavailable()
	}
	// A successful response must represent exactly one identified account.
	// Reject appended JSON or garbage instead of trusting a valid prefix.
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return serviceAuthorization{}, serviceAuthUnavailable()
	}
	if authorization.Status != "authorized" {
		reason := safeCoreReason(authorization.Reason)
		if reason == "" {
			reason = serviceAuthReasonInvalid
		}
		return authorization, &serviceAuthRejection{status: coreReasonStatus(reason), reason: reason}
	}
	if strings.TrimSpace(authorization.AccountID) == "" {
		return serviceAuthorization{}, &serviceAuthRejection{status: http.StatusUnauthorized, reason: serviceAuthReasonInvalid}
	}
	if authorization.Level < 2 {
		return authorization, &serviceAuthRejection{status: http.StatusForbidden, reason: "plus_required"}
	}
	// A successful verdict must name the player instance; without it the
	// grant could not be bound to one Player session.
	if strings.TrimSpace(authorization.PlayerSessionID) == "" {
		return serviceAuthorization{}, &serviceAuthRejection{status: http.StatusUnauthorized, reason: "player_instance_required"}
	}
	return authorization, nil
}

func validateServiceToken(token, deviceID string) (serviceAuthorization, bool) {
	authorization, rejection := validateServiceTokenDetailed(token, deviceID)
	return authorization, rejection == nil
}

func searchProviderServersSubset(query PlaybackPrepareRequest, parent context.Context, servers []ProviderServer) []ProviderSearchResult {
	results := make([]ProviderSearchResult, 0)
	if query.ManifestSnapshots == nil {
		query.ManifestSnapshots = newProviderSnapshotStore()
	}
	for _, server := range servers {
		if parent.Err() != nil {
			break
		}
		if !server.Enabled || server.ManifestURL == "" || !containsString(query.AuthorizedAddonIDs, server.ID) {
			continue
		}
		minimalContract := false
		manifest, snapshotStatus := query.ManifestSnapshots.manifest(parent, server)
		if snapshotStatus != "ok" {
			continue
		}
		minimalContract = manifest.Search.supported()
		providerID := providerLabelForServer(server, manifest)
		if isRSSProviderURL(server.ManifestURL) || containsString(manifest.Capabilities, "rss-search") {
			results = append(results, searchRSSProvider(parent, server, query)...)
			continue
		}
		if hasStremioStreams(manifest) {
			results = append(results, searchStremioStreams(parent, server, manifest, query)...)
			continue
		}
		manifestValid := false
		for _, capability := range manifest.Capabilities {
			if capability == "magnet.search" {
				base, baseErr := url.Parse(server.ManifestURL)
				declared, declaredErr := url.Parse(manifest.Endpoints["search"])
				if baseErr == nil && declaredErr == nil && manifestIdentityAcceptsServer(server, manifest) && manifest.Endpoints["search"] != "" {
					resolved := base.ResolveReference(declared)
					if (base.Scheme == "https" || base.Scheme == "http") && resolved.Scheme == base.Scheme && resolved.Host == base.Host && resolved.User == nil && base.User == nil {
						server.SearchURL = resolved.String()
						manifestValid = true
					}
				}
				break
			}
		}
		if !manifestValid {
			continue
		}
		if minimalContract {
			ctx, cancel := context.WithTimeout(parent, 20*time.Second)
			results = append(results, searchMinimalProvider(ctx, server.SearchURL, providerID, query)...)
			cancel()
			continue
		}
		endpoint, err := url.Parse(server.SearchURL)
		if err != nil {
			continue
		}
		params := endpoint.Query()
		params.Set("title", query.Title)
		params.Set("titleEnglish", query.TitleEnglish)
		params.Set("titleRomaji", query.TitleRomaji)
		params.Set("season", fmt.Sprintf("%d", query.Season))
		params.Set("ep", fmt.Sprintf("%d", query.Episode))
		endpoint.RawQuery = params.Encode()
		ctx, cancel := context.WithTimeout(parent, 20*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("X-Search-Timeout-Ms", fmt.Sprint(providerSearchBudgetMS(ctx)))
		resp, err := providerHTTPClient.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			var payload struct {
				Sources []ProviderSearchResult `json:"sources"`
			}
			if decodeProviderJSON(resp.Body, 4<<20, &payload) == nil {
				for _, result := range payload.Sources {
					result.Provider = providerID
					result.NeedsTitleMatch = true
					if hash, valid := normalizedMagnetHash(result.Magnet); valid {
						result.InfoHash = hash
						results = append(results, result)
					}
				}
			}
		}
		if resp != nil {
			resp.Body.Close()
		}
		cancel()
	}
	return results
}

// probeMixFileContext lê as tracks do contêiner real. O resultado alimenta o
// manifesto; o frontend não consegue declarar uma faixa que não exista.
func probeMixFileContext(discovery context.Context, magnet string, generation ...uint64) {
	swarmMu.RLock()
	cl := torrentClient
	parent := playbackContext
	if discovery != nil {
		parent = discovery
	}
	probeCache := playbackInputs
	if len(generation) > 0 && generation[0] != playbackGeneration {
		swarmMu.RUnlock()
		return
	}
	swarmMu.RUnlock()

	resolvedSource := resolveMediaSource(magnet)
	var parsed ffprobeOutput
	if resolvedSource.DirectURL != "" {
		sum := sha256.Sum256([]byte(resolvedSource.DirectURL))
		cacheKey := hex.EncodeToString(sum[:])
		var cacheHit bool
		parsed, cacheHit = readProbeCache(cacheKey, "direct")
		if !cacheHit {
			probeCtx, cancelProbe := context.WithTimeout(parent, 12*time.Second)
			var probeErr error
			parsed, probeErr = probeCachedInput(probeCtx, probeCache, magnet)
			cancelProbe()
			if probeErr != nil {
				return
			}
			writeProbeCache(cacheKey, "direct", parsed)
		}
	} else {
		if cl == nil {
			return
		}
		t, err := addPlaybackTorrent(parent, cl, resolvedSource.Magnet)
		if err != nil {
			return
		}
		select {
		case <-t.GotInfo():
		case <-parent.Done():
			return
		case <-time.After(25 * time.Second):
			if t.Info() == nil {
				return
			}
		}
		video, selectErr := selectSourceVideo(parent, t.Files(), magnet)
		if selectErr != nil || video == nil {
			return
		}
		paths := []string{}
		for _, file := range t.Files() {
			paths = append(paths, file.DisplayPath())
		}
		wanted, _ := parent.Value(episodeContextKey{}).(episodeContext)
		sidecars := selectEpisodeSidecars(paths, video.DisplayPath(), wanted)
		swarmMu.Lock()
		if len(generation) == 0 || generation[0] == playbackGeneration {
			probedSidecars[magnet] = sidecars
		}
		swarmMu.Unlock()
		// A seekable local range input lets ffprobe inspect headers/tail metadata
		// without prioritizing the complete video or first trying a non-seekable pipe.
		infoHashHex := t.InfoHash().HexString()
		var cacheHit bool
		parsed, cacheHit = readProbeCache(infoHashHex, video.DisplayPath())
		if !cacheHit {
			probeCtx, cancelProbe := context.WithTimeout(parent, 8*time.Second)
			var probeErr error
			parsed, probeErr = probeCachedInput(probeCtx, probeCache, magnet)
			cancelProbe()
			if probeErr != nil {
				return
			}
			writeProbeCache(infoHashHex, video.DisplayPath(), parsed)
		}
	}
	if resolvedSource.AudioHint != "" {
		for i := range parsed.Streams {
			if parsed.Streams[i].CodecType == "audio" {
				lang := strings.ToLower(strings.TrimSpace(parsed.Streams[i].Tags.Language))
				if lang == "" || lang == "und" {
					parsed.Streams[i].Tags.Language = resolvedSource.AudioHint
				}
			}
		}
	}
	qualities := map[string]bool{}
	audios := map[string]bool{}
	subs := map[string]bool{}
	videoSeen := false
	for _, stream := range parsed.Streams {
		language := strings.TrimSpace(stream.Tags.Language)
		if language == "" {
			language = strings.TrimSpace(stream.Tags.Title)
		}
		if language == "" {
			language = "Original"
		}
		switch stream.CodecType {
		case "video":
			if videoSeen || stream.Disposition.AttachedPic != 0 {
				continue
			}
			videoSeen = true
			quality := qualityForHeight(stream.Height)
			qualities[quality] = true
		case "audio":
			audios[language] = true
		case "subtitle":
			subs[language] = true
		}
	}
	swarmMu.Lock()
	if len(generation) > 0 && generation[0] != playbackGeneration {
		swarmMu.Unlock()
		return
	}
	if !compatibleWithActiveSourceLocked(magnet, parsed) {
		delete(probedSidecars, magnet)
		for index, source := range activeLinks {
			if source == magnet {
				activeLinks = append(activeLinks[:index], activeLinks[index+1:]...)
				break
			}
		}
		swarmMu.Unlock()
		return
	}
	probedStreams[magnet] = parsed.Streams
	probedFormats[magnet] = parsed
	_, probedDuration, hasValidDuration := sourceTiming(parsed)
	for quality := range qualities {
		if quality != "unknown" && !containsString(currentMixQualities, quality) {
			currentMixQualities = append(currentMixQualities, quality)
		}
	}
	refreshAudioSelectionLocked()
	for language := range subs {
		if !containsString(currentMixSubs, language) {
			currentMixSubs = append(currentMixSubs, language)
		}
	}
	swarmMu.Unlock()
	if hasValidDuration && probedDuration > 0 {
		broadcastWSEvent("manifest", buildCurrentManifest())
	}
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func qualityHeight(quality string) string {
	return strconv.Itoa(qualityPixels(quality))
}

func selectVariantQualities(available []string) []string {
	return orderedExistingQualities(available)
}

// materializeVideo retains full-file export/test support. Normal playback uses
// newProgressiveMediaInputCache and never calls this full-copy loader.
func materializeVideo(ctx context.Context, magnet string, index int) (string, error) {
	swarmMu.RLock()
	cl := torrentClient
	swarmMu.RUnlock()
	if cl == nil {
		return "", fmt.Errorf("torrent client indisponível")
	}
	t, err := addPlaybackTorrent(ctx, cl, resolveMediaSource(magnet).Magnet)
	if err != nil {
		return "", err
	}
	select {
	case <-t.GotInfo():
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(25 * time.Second):
		if t.Info() == nil {
			return "", fmt.Errorf("metadata timeout")
		}
	}
	video, selectErr := selectSourceVideo(ctx, t.Files(), magnet)
	if selectErr != nil {
		return "", selectErr
	}
	if video == nil {
		return "", fmt.Errorf("vídeo não encontrado")
	}
	dir := filepath.Join(os.TempDir(), "anirium-mix", "inputs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("source-%d-%d%s", index, time.Now().UnixNano(), filepath.Ext(video.DisplayPath())))
	video.Download()
	reader := video.NewReader()
	defer reader.Close()
	stopReader := context.AfterFunc(ctx, func() { reader.Close() })
	defer stopReader()
	out, err := os.Create(path)
	if err != nil {
		return "", err
	}
	copied, copyErr := io.Copy(out, io.LimitReader(reader, video.Length()))
	if copyErr == nil && copied != video.Length() {
		copyErr = io.ErrUnexpectedEOF
	}
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", closeErr
	}
	return path, nil
}

type hlsSegment struct {
	duration string
	path     string
	size     int64
}

func copyFile(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(destination)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func chooseBestSegment(sources [][]hlsSegment, position int) (hlsSegment, bool) {
	var best hlsSegment
	found := false
	referenceDuration := 0.0
	for _, source := range sources {
		if position < 0 || position >= len(source) {
			continue
		}
		candidate := source[position]
		duration, err := strconv.ParseFloat(candidate.duration, 64)
		if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 || candidate.size <= 0 {
			continue
		}
		if !found {
			referenceDuration = duration
		}
		if math.Abs(duration-referenceDuration) > 0.05 {
			continue
		}
		if !found || candidate.size < best.size {
			best = candidate
			found = true
		}
	}
	return best, found
}

func transcodeSourceToHLS(input, dir, quality string, parents ...context.Context) ([]hlsSegment, error) {
	if qualityPixels(quality) == 0 {
		return nil, fmt.Errorf("invalid video quality: %q", quality)
	}
	parent := context.Background()
	if len(parents) > 0 {
		parent = parents[0]
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	releaseSlot, slotErr := acquireVideoSlot(parent, quality)
	if slotErr != nil {
		return nil, slotErr
	}
	defer releaseSlot()
	return transcodeVideoWithOwnedSlot(parent, input, dir, quality)
}

// Caller owns a video slot through both input acquisition and encoding.
func transcodeVideoWithOwnedSlot(parent context.Context, input, dir, quality string) ([]hlsSegment, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	playlist := filepath.Join(dir, "source.m3u8")
	segmentPattern := filepath.Join(dir, "segment-%06d.ts")
	ctx, cancel := context.WithTimeout(parent, 20*time.Minute)
	defer cancel()
	preset := "superfast"
	threads := "4"
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		preset = "veryfast"
		threads = "2"
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-i", input, "-map", "0:V:0", "-an", "-vf", "fps=24,scale=-2:" + qualityHeight(quality), "-fps_mode", "passthrough", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-preset", preset}
	if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		args = append(args, "-tune", "zerolatency")
	}
	args = append(args, "-g", "96", "-keyint_min", "96", "-sc_threshold", "0", "-force_key_frames", "expr:gte(t,n_forced*4)", "-f", "hls", "-hls_time", "4", "-hls_flags", "independent_segments+temp_file", "-hls_playlist_type", "event", "-hls_list_size", "0", "-hls_segment_filename", segmentPattern, playlist)
	if err := mediaCommandContext(ctx, mediaTool("ffmpeg"), boundedTranscodeArgs(args, threads)...).Run(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(playlist)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	segments := make([]hlsSegment, 0)
	var duration string
	for _, line := range lines {
		if strings.HasPrefix(line, "#EXTINF:") {
			duration = strings.TrimSuffix(strings.TrimPrefix(line, "#EXTINF:"), ",")
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || duration == "" {
			continue
		}
		path := filepath.Join(dir, line)
		if info, statErr := os.Stat(path); statErr == nil {
			segments = append(segments, hlsSegment{duration: duration, path: path, size: info.Size()})
		}
		duration = ""
	}
	return segments, nil
}

// buildVariant transforma cada fonte para o mesmo formato HLS e monta a
// playlist final segmento a segmento. Para cada posição temporal, o mixer
// escolhe o menor segmento compatível dentro da mesma variante normalizada,
// mantendo fallback para fontes que tenham a mesma posição quando outra falha.
func buildVariant(magnets []string, quality string, generation uint64) {
	swarmMu.RLock()
	if generation != playbackGeneration {
		swarmMu.RUnlock()
		return
	}
	ctx, cancel := context.WithTimeout(continuousContextLocked(), 30*time.Minute)
	inputCache := playbackInputs
	defer cancel()
	id := playbackVariantID(generation, quality)
	variantMu.Lock()
	if existing, ok := variantRuntimes[id]; ok && (existing.Status == "preparing" || existing.Status == "ready") {
		variantMu.Unlock()
		swarmMu.RUnlock()
		return
	}
	dir, err := os.MkdirTemp("", "anirium-mix-"+id+"-")
	if err != nil {
		variantMu.Unlock()
		swarmMu.RUnlock()
		return
	}
	defer retireMediaDirectory(playbackContext, dir)()
	variantRuntimes[id] = &variantRuntime{MixVariant: MixVariant{ID: id, Quality: quality, Status: "preparing"}, Dir: dir}
	variantMu.Unlock()
	swarmMu.RUnlock()

	producers := make([]hlsProducer, 0, len(magnets))
	for index, magnet := range magnets {
		if ctx.Err() != nil {
			return
		}
		swarmMu.RLock()
		eligible := generation == playbackGeneration && videoSupportsQuality(probedStreams[magnet], quality)
		swarmMu.RUnlock()
		if !eligible {
			continue
		}
		producers = append(producers, hlsProducer{source: magnet, inputStream: "0:V:0", playlist: "source.m3u8", clockStream: "v:0", run: func(jobContext context.Context, sourceDir string) error {
			return runQueuedVideoInput(jobContext, quality, func() error {
				input, release, err := inputCache.acquire(jobContext, magnet, index)
				if err != nil {
					return err
				}
				defer release()
				_, err = transcodeVideoWithOwnedSlot(jobContext, input, sourceDir, quality)
				return err
			})
		}})
	}
	if len(producers) == 0 {
		markVariantStalled(id)
		return
	}
	if err := publishIncrementalHLS(ctx, dir, producers, func(progress hlsProgress) { publishRuntimeProgress(ctx, id, "master.m3u8", progress) }); err != nil {
		markVariantStalled(id, err)
	}
}

func markVariantStalled(id string, causes ...error) {
	variantMu.Lock()
	defer variantMu.Unlock()
	if runtime, ok := variantRuntimes[id]; ok {
		if len(causes) > 0 {
			runtime.processingError = causes[0]
		}
		runtime.ProcessingFailed = true
		runtime.ProcessingComplete = false
		// Keep the immutable published prefix reachable by an attached player.
		// No ENDLIST is added: this is not a completed episode.
		if runtime.BufferedSeconds > 0 && runtime.PlaylistURL != "" {
			runtime.Status = "ready"
			return
		}
		runtime.Status = "stalled"
	}
}

// Atualizador de telemetria em tempo real do torrent e taxa de upload/seed
func startStatsTracker() {
	lastStatsCheck = time.Now()
	ticker := time.NewTicker(1 * time.Second)

	for range ticker.C {
		now := time.Now()
		elapsed := now.Sub(lastStatsCheck).Seconds()
		if elapsed <= 0 {
			elapsed = 1
		}

		// Snapshot inputs under brief RLock so torrentClient's internal mutex
		// is never acquired while holding swarmMu.
		swarmMu.RLock()
		cl := torrentClient
		linksSnapshot := append([]string(nil), activeLinks...)
		magnetsSnapshot := append([]string(nil), playbackMagnets...)
		swarmMu.RUnlock()

		var (
			currentWritten          int64
			currentRead             int64
			peersTotal              int
			matchedPlaybackTorrents int
			activeSwarmReads        map[string]int64
		)
		if cl != nil {
			activeHashes := activeTorrentHashes(linksSnapshot)
			wantedPlaybackHashes := activeTorrentHashes(magnetsSnapshot)
			activeSwarmReads = make(map[string]int64, len(activeHashes))
			for _, tor := range cl.Torrents() {
				hexHash := tor.InfoHash().HexString()
				if wantedPlaybackHashes[hexHash] {
					matchedPlaybackTorrents++
				}
				if !activeHashes[hexHash] {
					continue
				}
				st := tor.Stats()
				peersTotal += st.ActivePeers
				activeSwarmReads[hexHash] = st.BytesReadData.Int64()
			}
			cStats := cl.ConnStats()
			currentWritten = cStats.BytesWrittenData.Int64()
			currentRead = cStats.BytesReadData.Int64()
		}

		swarmMu.Lock()
		if cl != nil {
			observedTransferCapacity.observeSwarms(activeSwarmReads, elapsed)

			// Remove sessões inativas de streaming (>60s sem requests)
			for k, s := range activeSessions {
				if now.Sub(s.UpdatedAt) > 60*time.Second {
					delete(activeSessions, k)
				}
			}

			// Taxa e Total de Upload (Limitado para Fairness)
			diffWritten := currentWritten - lastBytesWritten
			if diffWritten < 0 {
				diffWritten = 0
			}
			lastBytesWritten = currentWritten

			speedUpKB := float64(diffWritten) / elapsed / 1024.0
			if speedUpKB > 1024.0 {
				uploadRateStr = fmt.Sprintf("%.2f MB/s", speedUpKB/1024.0)
			} else {
				uploadRateStr = fmt.Sprintf("%.1f KB/s", speedUpKB)
			}

			// Taxa e Total de Download
			diffRead := currentRead - lastBytesRead
			if diffRead < 0 {
				diffRead = 0
			}
			lastBytesRead = currentRead

			speedDownKB := float64(diffRead) / elapsed / 1024.0
			if speedDownKB > 1024.0 {
				downloadRateStr = fmt.Sprintf("%.2f MB/s", speedDownKB/1024.0)
			} else {
				downloadRateStr = fmt.Sprintf("%.1f KB/s", speedDownKB)
			}

			// Formatação de Consumo Acumulado
			if currentRead > 1024*1024*1024 {
				totalDownloadedStr = fmt.Sprintf("%.2f GB", float64(currentRead)/(1024*1024*1024))
			} else {
				totalDownloadedStr = fmt.Sprintf("%.1f MB", float64(currentRead)/(1024*1024))
			}

			if currentWritten > 1024*1024*1024 {
				totalUploadedStr = fmt.Sprintf("%.2f GB", float64(currentWritten)/(1024*1024*1024))
			} else {
				totalUploadedStr = fmt.Sprintf("%.1f MB", float64(currentWritten)/(1024*1024))
			}

			connectedPeers = peersTotal
			cachedActiveTorrentSwarms = matchedPlaybackTorrents
		}
		lastStatsCheck = now
		swarmMu.Unlock()
	}
}

func restrictLegacyPlayback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		switch r.URL.Path {
		case "/stream", "/set-mix", "/tracks":
			http.Error(w, "Legacy playback endpoint removed; use authenticated playback preparation", http.StatusGone)
			return
		}
		if r.URL.Query().Has("magnet") || r.URL.Query().Has("magnets") {
			http.Error(w, "Provider inputs are accepted only through authorized discovery", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		switch r.URL.Path {
		case "/manifest", "/stats", "/providers":
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if _, rejection := validateServiceTokenDetailed(token, r.Header.Get("X-Anirium-Device")); rejection != nil {
				writeServiceAuthRejection(w, rejection)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/hls/") || r.URL.Path == "/subtitles" || r.URL.Path == "/playback/subtitles" || r.URL.Path == "/playback/variant" || r.URL.Path == "/playback/window" || r.URL.Path == "/playback/buffer" || r.URL.Path == "/playback/session" {
			ticket := r.URL.Query().Get("playbackTicket")
			if rejection := validatePlaybackGrantRejection(ticket); rejection != nil {
				writeServiceAuthRejection(w, rejection)
				return
			}
			globalSessionManager.TouchByTicket(ticket)
		}
		next.ServeHTTP(w, r)

	})
}

func startHTTPServer(port int, listener net.Listener) {
	server := newLocalHTTPServer(port)
	_ = server.Serve(listener)
}

func newServiceHTTPHandler(port int) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", handleWebSocket)
	mux.HandleFunc("/playback/session", handlePlaybackSession)
	mux.HandleFunc("/playback/window", handlePlaybackWindow)
	mux.HandleFunc("/playback/buffer", handlePlaybackBuffer)
	mux.HandleFunc("/playback/subtitles", handleSubtitleBundle)
	mux.HandleFunc("/playback/peers", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		ticket := strings.TrimSpace(r.URL.Query().Get("playbackTicket"))
		if rejection := validatePlaybackGrantRejection(ticket); rejection != nil {
			writeServiceAuthRejection(w, rejection)
			return
		}
		var input struct {
			Peers []string `json:"peers"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&input) != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		peerInfos := make([]torrent.PeerInfo, 0, len(input.Peers))
		for _, raw := range input.Peers {
			host, portStr, err := net.SplitHostPort(strings.TrimSpace(raw))
			if err != nil {
				continue
			}
			ip := net.ParseIP(host)
			portNum, err := strconv.Atoi(portStr)
			if ip == nil || err != nil || portNum <= 0 || portNum > 65535 {
				continue
			}
			peerInfos = append(peerInfos, torrent.PeerInfo{
				Addr:   &net.TCPAddr{IP: ip, Port: portNum},
				Source: torrent.PeerSourceDirect,
			})
		}
		added := 0
		swarmMu.RLock()
		cl := torrentClient
		swarmMu.RUnlock()
		if cl != nil && len(peerInfos) > 0 {
			for _, t := range cl.Torrents() {
				t.AddPeers(peerInfos)
				added += len(peerInfos)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"injected": added})
	})
	mux.HandleFunc("/playback/renew", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", 405)
			return
		}
		var input struct {
			Ticket string `json:"playbackTicket"`
			Token  string `json:"token"`
			Device string `json:"deviceId"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&input) != nil {
			http.Error(w, "Playback renewal unauthorized", 401)
			return
		}
		if rejection := renewPlaybackGrantDetailed(input.Ticket, input.Token, input.Device); rejection != nil {
			writeServiceAuthRejection(w, rejection)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"authorized"}`)
	})

	mux.HandleFunc("/ui/show", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		if r.RemoteAddr != "" {
			if remoteHost, _, splitErr := net.SplitHostPort(r.RemoteAddr); splitErr == nil {
				if ip := net.ParseIP(remoteHost); ip == nil || !ip.IsLoopback() {
					http.Error(w, "Loopback only", http.StatusForbidden)
					return
				}
			}
		}
		if globalHwnd != 0 {
			procPostMessageW.Call(uintptr(globalHwnd), WM_SHOW_WINDOW, 0, 0)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	mux.HandleFunc("/ui/locale", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			delta := snapshotServiceUIDelta()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok":     true,
				"locale": delta.Locale,
				"delta":  delta,
			})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, POST, OPTIONS")
			http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Locale   string `json:"locale"`
			Language string `json:"language"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			http.Error(w, "Invalid JSON", http.StatusBadRequest)
			return
		}
		requested := strings.TrimSpace(body.Locale)
		if requested == "" {
			requested = strings.TrimSpace(body.Language)
		}
		applied := setServiceLocale(requested)
		broadcastWSEvent("locale_changed", map[string]interface{}{
			"locale": applied,
		})
		delta := snapshotServiceUIDelta()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":     true,
			"locale": applied,
			"delta":  delta,
		})
	})

	mux.HandleFunc("/ui/context", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST, OPTIONS")
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			AccountID   string         `json:"accountId"`
			DisplayName string         `json:"displayName"`
			AvatarURL   string         `json:"avatarUrl"`
			DeviceID    string         `json:"deviceId"`
			Locale      string         `json:"locale"`
			Theme       inspectorTheme `json:"theme"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
			http.Error(w, "Invalid JSON", http.StatusBadRequest)
			return
		}
		upsertSiteContext(body.AccountID, body.DisplayName, body.AvatarURL, body.DeviceID, body.Locale, body.Theme)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":         true,
			"instanceId": serviceInstanceID,
			"version":    serviceVersion,
		})
	})

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		lanIP := detectPrimaryLANIPv4()
		resp := HealthResponse{
			PlaybackIdentityVersion: 2,
			Status:                  "online",
			InstanceID:              serviceInstanceID,
			Service:                 "Anirium Player Pro Torrent Node",
			Version:                 serviceVersion,
			Port:                    port,
			IsNative:                true,
			Engine:                  "anirium-native-torrent",
			LogFailures:             serviceLog.failures.Load(),
			LanIP:                   lanIP,
			LanURL:                  formatLANServiceURL(lanIP, port),
			Locale:                  currentServiceLocale(),
		}
		json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/providers", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		providerMu.RLock()
		servers := append([]ProviderServer(nil), providerServers...)
		providerMu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"success": true, "providers": servers})
	})

	// O Player envia apenas contexto de episódio. Magnets são descobertos pelo
	// serviço através dos servidores de providers autorizados.
	mux.HandleFunc("/playback/prepare", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method != http.MethodPost {
			http.Error(w, "POST obrigatório", http.StatusMethodNotAllowed)
			return
		}
		input, inputErr := decodePlaybackPrepare(r.Body)
		if inputErr != nil {
			http.Error(w, "Payload inválido", http.StatusBadRequest)
			return
		}
		outcome := executePlaybackPrepare(r.Context(), input, nil)
		if outcome.Rejection != nil {
			writeServiceAuthRejection(w, outcome.Rejection)
			return
		}
		if outcome.StatusCode == 0 {
			return
		}
		if outcome.PlainError != "" {
			http.Error(w, outcome.PlainError, outcome.StatusCode)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if outcome.StatusCode != http.StatusOK {
			w.WriteHeader(outcome.StatusCode)
		}
		json.NewEncoder(w).Encode(outcome.Body)
	})

	mux.HandleFunc("/playback/variant", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		quality, err := decodeVariantQuality(r.URL.Query())
		if err != nil {
			http.Error(w, "Invalid quality request", http.StatusBadRequest)
			return
		}
		preparePlaybackMu.Lock()
		defer preparePlaybackMu.Unlock()
		if playbackShuttingDown {
			http.Error(w, "Service shutting down", http.StatusServiceUnavailable)
			return
		}
		swarmMu.RLock()
		generation := playbackGeneration
		swarmMu.RUnlock()
		if !requestVideoVariant(quality, generation) {
			http.Error(w, "Quality not available", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	// Telemetria do nó em JSON (Peers, taxa de seed e mix ativo)
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		swarmMu.RLock()
		linksCopy := make([]string, len(activeLinks))
		copy(linksCopy, activeLinks)

		sessionsCopy := make([]StreamSession, 0, len(activeSessions))
		now := time.Now()
		for _, s := range activeSessions {
			// Mantém sessões que enviaram heartbeat/leitura nos últimos 45 segundos
			if now.Sub(s.UpdatedAt) < 45*time.Second {
				sessionsCopy = append(sessionsCopy, *s)
			}
		}

		delta := snapshotServiceUIDeltaLocked()
		ui := serviceUIStringsForLocale(delta.Locale)
		resp := StatsResponse{
			Peers:           delta.Peers,
			UploadRate:      delta.UploadRate,
			DownloadRate:    delta.DownloadRate,
			TotalDownloaded: delta.TotalDownloaded,
			TotalUploaded:   delta.TotalUploaded,
			FairnessLimit:   fairnessLimitStr,
			ActiveMix:       delta.ResolvedActiveTitle(ui),
			MixDuration:     delta.ResolvedMixDuration(ui),
			MixQualities:    delta.MixQualities,
			MixAudios:       delta.MixAudios,
			MixSubtitles:    delta.MixSubtitles,
			ActiveLinks:     linksCopy,
			ActiveTorrents:  len(activeTorrentHashes(linksCopy)),
			ActiveSessions:  sessionsCopy,
			Port:            port,
			Status:          "online",
			Locale:          delta.Locale,
			Delta:           &delta,
		}
		swarmMu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	})

	// Snapshot pequeno e estável para o player: não expõe detalhes internos do
	// swarm e permite atualizar as opções sem reconsultar os providers.
	mux.HandleFunc("/manifest", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		swarmMu.RLock()
		links := len(activeLinks)
		generation := playbackGeneration
		catalogIdentity := currentCatalogIdentity
		qualities := append([]string(nil), currentMixQualities...)
		episodeDuration := playbackEpisodeDurationLocked()
		audioChoices := append([]string(nil), currentMixAudios...)
		subs := append([]string(nil), currentMixSubs...)
		subtitleTracks := manifestSubtitleTracksLocked()
		audioTracks := manifestAudioTracksLocked()
		audios := []string{}
		for _, track := range audioTracks {
			if track.Status == "ready" {
				audios = append(audios, track.Language)
			}
		}
		peers := connectedPeers
		rateSnapshot := downloadRateStr
		variants := []MixVariant{}
		manifestQualities := expandDownscaleQualities(selectVariantQualities(qualities))
		discoveryComplete := playbackDiscoveryComplete
		for _, quality := range manifestQualities {
			if quality != "" {
				variant := MixVariant{
					ID: playbackVariantID(generation, quality), Quality: quality,
					AudioLanguages: append([]string(nil), audios...), SubtitleCount: len(subs),
					Status: "available", PeerCount: peers,
				}
				if requestedVariants[variant.ID] {
					variant.Status = "preparing"
				}
				variantMu.RLock()
				if runtime, ok := variantRuntimes[variant.ID]; ok {
					variant = runtime.MixVariant
					variant.PeerCount = peers
				}
				variantMu.RUnlock()
				if window := currentPlaybackWindow; window != nil && window.ctx.Err() == nil && window.Quality == quality && window.Status == "preparing" {
					variant = preparingWindowVariant(variant)
				}
				if window := currentPlaybackWindow; window != nil && window.ctx.Err() == nil && window.Quality == quality && window.Status == "stalled" {
					variant = stalledWindowVariant(variant)
				}
				if window := currentPlaybackWindow; window != nil && window.ctx.Err() == nil && window.Status == "ready" {
					if window.Quality == quality {
						variantMu.RLock()
						if runtime := variantRuntimes[window.ID+"-video"]; runtime != nil {
							variant = runtime.MixVariant
							variant.PlaylistURL = window.PlaylistURL
							variant.PeerCount = peers
						}
						variantMu.RUnlock()
					} else {
						variant.Status, variant.PlaylistURL = "available", ""
						variant.ProcessingFailed = false
					}
				}
				variant.AudioLanguages = append([]string(nil), audios...)
				variant.SubtitleCount = len(subtitleTracks)
				if variant.Status == "ready" && !audioPlaybackReady(audioTracks) {
					variant.Status = audioPreparationStatus(audioTracks)
					variant.PlaylistURL = ""
					variant.BufferPercent = 0
				}
				variants = append(variants, variant)
			}
		}
		skipTimes := resolveCurrentSkipTimesLocked(currentSkipMALID, currentSkipEpisode)
		inventoryScanning := playbackInventoryScanning
		swarmMu.RUnlock()
		manifestStatus, bufferPercent := manifestAvailability(variants, discoveryComplete)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(MixManifest{
			CatalogIdentity:       &catalogIdentity,
			SkipTimes:             skipTimes,
			InventoryScanning:     inventoryScanning,
			SubtitleBundleVersion: 1,
			WindowOnDemand:        true,
			ContinuousBuffer:      discoveryComplete && os.Getenv("ANIRIUM_CONTINUOUS_BUFFER") == "1",
			EpisodeDuration:       episodeDuration,
			Version:               1, QualityOnDemand: true, Status: manifestStatus, ActiveLinks: links, Peers: peers,
			Qualities: manifestQualities, Audios: audios, Subtitles: subs,
			SubtitleTracks: subtitleTracks,
			AudioTracks:    audioTracks,
			AudioChoices:   audioChoices,
			Variants:       variants, BufferPercent: bufferPercent, DownloadRate: rateSnapshot,
		})
	})

	// Tradução gratuita sob demanda de blocos WebVTT para o idioma preferido do usuário.
	mux.HandleFunc("/api/subtitle/translate", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var payload struct {
			VTT        string `json:"vtt"`
			TargetLang string `json:"targetLang"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&payload); err != nil || strings.TrimSpace(payload.VTT) == "" {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		translated, cached, err := translateWebVTT(ctx, payload.VTT, payload.TargetLang)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"vtt": payload.VTT, "translated": false, "cached": false})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"vtt": translated, "translated": true, "cached": cached})
	})

	// Marca episódio como concluído (regra total - 5 min) para retenção inteligente.
	mux.HandleFunc("/api/cache/episode-watched", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var payload struct {
			EpisodeKey string `json:"episodeKey"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&payload); err != nil || strings.TrimSpace(payload.EpisodeKey) == "" {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}
		globalEpisodeRetention.markCompleted(payload.EpisodeKey)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	// Entrega playlists e segmentos produzidos pelo worker do mixer.
	mux.HandleFunc("/hls/", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		rel := strings.TrimPrefix(r.URL.Path, "/hls/")
		parts := strings.Split(rel, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.Contains(rel, "..") {
			http.Error(w, "Segmento inválido", http.StatusBadRequest)
			return
		}
		if parts[1] == "continuous.m3u8" {
			servePreparedWindowSequence(w, r, parts[0])
			return
		}
		if parts[1] == "continuous-master.m3u8" {
			servePreparedWindowMaster(w, r, parts[0])
			return
		}
		runtime, ok := readyVariantSnapshot(parts[0])
		if !ok {
			http.NotFound(w, r)
			return
		}
		if parts[1] == "master.m3u8" {
			swarmMu.RLock()
			tracks := audioTracksLocked()
			for _, window := range []*playbackWindow{currentPlaybackWindow, prefetchedPlaybackWindow} {
				if window != nil && parts[0] == window.ID+"-video" && window.ctx.Err() == nil {
					tracks = append([]AudioTrack(nil), window.AudioTracks...)
					break
				}
			}
			swarmMu.RUnlock()
			if runtime.muxedAudio {
				tracks = nil
			}
			if !audioPlaybackReady(tracks) {
				w.Header().Set("Retry-After", "1")
				http.Error(w, "Audio is still preparing", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprint(w, masterPlaylist(parts[0], tracks, r.URL.Query().Get("playbackTicket"), runtime.Bandwidth))
			return
		}
		path := filepath.Join(runtime.Dir, parts[1])
		if _, err := os.Stat(path); err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(parts[1], ".m3u8") {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		} else {
			w.Header().Set("Content-Type", "video/mp2t")
		}
		if strings.HasSuffix(path, ".m3u8") {
			data, err := os.ReadFile(path)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprint(w, authorizePlaylist(string(data), r.URL.Query().Get("playbackTicket")))
			return
		}
		http.ServeFile(w, r, path)
	})

	// Endpoint nativo para entrega direta das legendas (.srt / .ass / .vtt) extraídas do torrent
	var serveRawSubtitleHTTP func(w http.ResponseWriter, r *http.Request)
	mux.HandleFunc("/subtitles", func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		rawTrackID := r.URL.Query().Get("trackId")
		if targetLang, baseTrackID, isTranslated := parseTranslatedTrackID(rawTrackID); isTranslated {
			cloned := r.Clone(r.Context())
			q := cloned.URL.Query()
			q.Set("trackId", baseTrackID)
			cloned.URL.RawQuery = q.Encode()
			rec := newSubtitleResponseRecorder()
			serveRawSubtitleHTTP(rec, cloned)
			for k, vals := range rec.header {
				if strings.EqualFold(k, "Content-Length") {
					continue
				}
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			if rec.code != http.StatusOK {
				w.WriteHeader(rec.code)
				_, _ = io.WriteString(w, rec.body.String())
				return
			}
			tCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			translated, _, _ := translateWebVTT(tCtx, rec.body.String(), targetLang)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, translated)
			return
		}
		serveRawSubtitleHTTP(w, r)
	})
	serveRawSubtitleHTTP = func(w http.ResponseWriter, r *http.Request) {
		enableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		magnet := ""
		trackID := r.URL.Query().Get("trackId")
		if trackID == "" {
			http.Error(w, "ID de faixa obrigatório", http.StatusBadRequest)
			return
		}
		requestedIndex := -1
		swarmMu.RLock()
		bundleCache := playbackInputs
		swarmMu.RUnlock()
		if serveBundledSubtitle(w, r, bundleCache, trackID) {
			return
		}
		requestedFile := ""
		windowStart := -1.0
		if value := r.URL.Query().Get("start"); value != "" {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil || parsed < 0 || parsed > 86400 || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
				http.Error(w, "Janela de legenda inválida", http.StatusBadRequest)
				return
			}
			windowStart = parsed
		}
		swarmMu.RLock()
		mediaContext := playbackContext
		subtitleCache := playbackInputs
		subtitleContext, cancelSubtitle := subtitleRequestContext(r.Context(), mediaContext)
		defer cancelSubtitle()
		var remote *ProviderSubtitle
		for index, subtitle := range externalSubtitles {
			if trackID == fmt.Sprintf("external-%d-%d", playbackGeneration, index) {
				copy := subtitle
				remote = &copy
				break
			}
		}
		if remote != nil {
			swarmMu.RUnlock()
			content, err := externalSubtitleVTT(subtitleContext, *remote)
			if err != nil {
				http.Error(w, "Provider de legenda indisponível", http.StatusBadGateway)
				return
			}
			subtitleCache.rememberCompleteSubtitle(trackID)
			prepareSubtitleAlignmentReference(subtitleContext, subtitleCache, remote.Language, extractCachedSubtitle)
			alignment := "unverified"
			if adjusted, verified := alignExternalSubtitleToVideo(subtitleCache, remote.Language, content, trackID); verified {
				content, alignment = adjusted, "verified"
			}
			w.Header().Set("X-Anirium-Subtitle-Alignment", alignment)
			w.Header().Set("X-Anirium-Subtitle-Complete", "1")
			w.Header().Set("X-Anirium-Subtitle-Offset", "0.000")
			w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprint(w, content)
			return
		}
		if trackID != "" {
			magnet = ""
			for _, track := range subtitleTracksLocked() {
				if track.ID == trackID {
					magnet = track.Source
					requestedIndex = track.StreamIndex
					requestedFile = track.FilePath
					break
				}
			}
		}
		swarmMu.RUnlock()
		if magnet == "" {
			http.Error(w, "Faixa de legenda não encontrada", http.StatusNotFound)
			return
		}

		swarmMu.RLock()
		client := torrentClient
		swarmMu.RUnlock()
		t, err := addPlaybackTorrent(subtitleContext, client, resolveMediaSource(magnet).Magnet)
		if err != nil {
			if subtitleContext.Err() != nil {
				http.Error(w, "Sessão de reprodução encerrada", http.StatusUnauthorized)
				return
			}
			http.Error(w, "Subtitle source unavailable", http.StatusBadRequest)
			return
		}

		select {
		case <-t.GotInfo():
		case <-subtitleContext.Done():
			http.Error(w, "Sessão de reprodução encerrada", http.StatusUnauthorized)
			return
		case <-time.After(25 * time.Second):
			if t.Info() == nil {
				http.Error(w, "Aguardando metadados do swarm P2P...", http.StatusGatewayTimeout)
				return
			}
		}

		var matchedSub *torrent.File

		for _, f := range t.Files() {
			if requestedFile != "" && f.DisplayPath() == requestedFile {
				matchedSub = f
			}
		}

		if matchedSub != nil {
			matchedSub.Download()
			reader := matchedSub.NewReader()
			defer reader.Close()
			readContext, cancelRead := context.WithTimeout(subtitleContext, 90*time.Second)
			defer cancelRead()
			stopReader := context.AfterFunc(readContext, func() { reader.Close() })
			defer stopReader()
			const maxSubtitleBytes = 16 << 20
			contentBytes, err := io.ReadAll(io.LimitReader(reader, maxSubtitleBytes+1))
			if len(contentBytes) > maxSubtitleBytes {
				http.Error(w, "Legenda excede o limite", http.StatusRequestEntityTooLarge)
				return
			}
			if err == nil && len(contentBytes) > 0 {
				vtt, conversionErr := convertSidecarVTT(readContext, contentBytes, filepath.Ext(matchedSub.DisplayPath()))
				if conversionErr != nil {
					http.Error(w, "Não foi possível converter a legenda selecionada", http.StatusUnprocessableEntity)
					return
				}
				if vtt != "" {
					subtitleCache.rememberCompleteSubtitle(trackID)
					w.Header().Set("X-Anirium-Subtitle-Alignment", "unverified")
					w.Header().Set("X-Anirium-Subtitle-Complete", "1")
					w.Header().Set("X-Anirium-Subtitle-Offset", "0.000")
					w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(vtt))
					return
				}
			}
		}

		// Alguns MKV/MP4 não possuem sidecar: a legenda está embutida como uma
		if requestedFile != "" {
			http.Error(w, "Não foi possível ler a faixa externa selecionada", http.StatusNotFound)
			return
		}
		// faixa do próprio vídeo. Extraímos somente a faixa solicitada para VTT.
		// Extraction failures are not missing tracks, regardless of language.
		videoFile, _ := selectSourceVideo(mediaContext, t.Files(), magnet)
		if videoFile != nil {
			if requestedIndex < 0 {
				http.Error(w, "Faixa de legenda não encontrada", http.StatusNotFound)
				return
			}
			waitContext := subtitleContext
			if windowStart < 0 {
				var cancelWait context.CancelFunc
				waitContext, cancelWait = context.WithTimeout(subtitleContext, 15*time.Second)
				defer cancelWait()
			}
			fast := r.URL.Query().Get("fast") == "1"
			if fast && windowStart >= 0 && subtitleCache != nil {
				fastAt := windowStart
				if value := r.URL.Query().Get("at"); value != "" {
					if parsed, parseErr := strconv.ParseFloat(value, 64); parseErr == nil && isFiniteWindowPosition(parsed) && parsed >= windowStart && parsed < windowStart+60 {
						fastAt = math.Floor(parsed/4) * 4
					}
				}
				fullKey := subtitleWindowKey{source: magnet, stream: requestedIndex, start: windowStart}
				if fullContent, ok := subtitleCache.cachedSubtitleWindow(fullKey); ok {
					w.Header().Set("X-Anirium-Subtitle-Alignment", embeddedSubtitleAlignment(subtitleCache, magnet))
					w.Header().Set("X-Anirium-Subtitle-Offset", strconv.FormatFloat(windowStart, 'f', 3, 64))
					w.Header().Set("X-Anirium-Subtitle-Partial", "0")
					w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					fmt.Fprint(w, fullContent)
					return
				}
				if fastContent, fastErr := extractCachedSubtitleSpan(waitContext, subtitleCache, magnet, requestedIndex, fastAt, 16); fastErr == nil {
					subtitleCache.bundle().recordFastHead(trackID, fastAt, fastAt+16, fastContent)
					_ = subtitleCache.prefetchSubtitleWindow(fullKey, func(shared context.Context) (string, error) {
						return extractSubtitleWindowInput(shared, subtitleCache, magnet, requestedIndex, windowStart)
					})
					w.Header().Set("X-Anirium-Subtitle-Alignment", embeddedSubtitleAlignment(subtitleCache, magnet))
					w.Header().Set("X-Anirium-Subtitle-Offset", strconv.FormatFloat(fastAt, 'f', 3, 64))
					w.Header().Set("X-Anirium-Subtitle-Partial", "1")
					w.Header().Set("X-Anirium-Subtitle-Coverage-End", strconv.FormatFloat(fastAt+16, 'f', 3, 64))
					w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					fmt.Fprint(w, fastContent)
					return
				}
			}
			if content, err := extractCachedSubtitleWindow(waitContext, subtitleCache, magnet, requestedIndex, windowStart); err == nil {
				if windowStart < 0 {
					subtitleCache.mu.Lock()
					delete(subtitleCache.externalSubtitleAlignmentSources, trackID)
					subtitleCache.mu.Unlock()
				}
				w.Header().Set("X-Anirium-Subtitle-Alignment", embeddedSubtitleAlignment(subtitleCache, magnet))
				if windowStart < 0 {
					subtitleCache.rememberCompleteSubtitle(trackID)
					w.Header().Set("X-Anirium-Subtitle-Complete", "1")
					w.Header().Set("X-Anirium-Subtitle-Offset", "0.000")
				}
				if windowStart >= 0 {
					w.Header().Set("X-Anirium-Subtitle-Offset", strconv.FormatFloat(windowStart, 'f', 3, 64))
				}
				w.Header().Set("X-Anirium-Subtitle-Partial", "0")
				w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				fmt.Fprint(w, content)
				return
			} else {
				var partialErr *partialSubtitleError
				if windowStart >= 0 && errors.As(err, &partialErr) {
					w.Header().Set("X-Anirium-Subtitle-Alignment", embeddedSubtitleAlignment(subtitleCache, magnet))
					w.Header().Set("X-Anirium-Subtitle-Offset", strconv.FormatFloat(windowStart, 'f', 3, 64))
					w.Header().Set("X-Anirium-Subtitle-Partial", "1")
					w.Header().Set("X-Anirium-Subtitle-Coverage-End", strconv.FormatFloat(windowStart+16, 'f', 3, 64))
					w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					fmt.Fprint(w, partialErr.content)
					return
				}
				if windowStart < 0 && err == context.DeadlineExceeded && subtitleContext.Err() == nil && subtitleCache.subtitlePreparationPending(subtitleWindowKey{source: magnet, stream: requestedIndex, start: -1}) {
					w.Header().Set("Retry-After", "2")
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusAccepted)
					return
				}
				status := http.StatusBadGateway
				if windowStart < 0 && subtitleContext.Err() == nil {
					if recovered, producer, ready := recoverCompleteEmbeddedSubtitle(subtitleCache, trackID); ready {
						w.Header().Set("X-Anirium-Subtitle-Alignment", embeddedSubtitleAlignment(subtitleCache, producer))
						w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
						w.Header().Set("Cache-Control", "no-store")
						fmt.Fprint(w, recovered)
						return
					}
				}
				message := "Não foi possível extrair a legenda selecionada"
				if err == context.DeadlineExceeded {
					status = http.StatusGatewayTimeout
					message = "Tempo esgotado aguardando os dados da legenda"
				}
				http.Error(w, message, status)
				return
			}
		}

		http.Error(w, "Faixa de legenda não encontrada no payload do torrent", http.StatusNotFound)
	}

	return restrictLegacyPlayback(mux)
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--diagnostics" {
		executable, err := os.Executable()
		if err == nil {
			err = runServiceDiagnostics(os.Stdout, filepath.Dir(executable))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	appendLog("=== Anirium Service Starting ===")
	options, optionErr := parseServiceStartupOptions(os.Args[1:])
	if optionErr != nil {
		fmt.Fprintln(os.Stderr, optionErr)
		os.Exit(2)
	}
	loadProviderServers()
	// Oculta a janela de console/cmd do Windows imediatamente (aplicação nativa de bandeja)
	consoleHwnd, _, _ := procGetConsoleWindow.Call()
	if consoleHwnd != 0 {
		procShowWindow.Call(consoleHwnd, SW_HIDE)
	}

	// 1. Garantir Instância Única Soberana
	// Verifica se a porta 4004 já está em uso por outra instância
	testConn, testErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", options.Port), 500*time.Millisecond)
	if testErr == nil {
		testConn.Close()
		appendLog("Found existing instance on port 4004")
		if !options.Headless {
			targetClass := utf16Ptr("AniriumServiceGUIClass")
			existingHwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(targetClass)), 0)
			if existingHwnd != 0 {
				appendLog("Restoring existing window")
				procShowWindow.Call(existingHwnd, SW_RESTORE)
				procShowWindow.Call(existingHwnd, SW_SHOWNORMAL)
				procSetForeground.Call(existingHwnd)
				os.Exit(0)
			}
			// Fallback via loopback HTTP caso a janela esteja em inicialização ou em outro desktop
			uiClient := &http.Client{Timeout: 500 * time.Millisecond}
			if resp, err := uiClient.Post(fmt.Sprintf("http://127.0.0.1:%d/ui/show", options.Port), "application/json", nil); err == nil {
				_ = resp.Body.Close()
				appendLog("Requested existing instance to restore window via loopback")
				os.Exit(0)
			}
		}
	}

	// 2. Abre a porta canônica do nó P2P (4004)
	canonicalPort := options.Port

	listener, lErr := listenLocalPlayerHTTP(canonicalPort)
	if lErr != nil {
		appendLog("Local listener unavailable; retrying")
		time.Sleep(1 * time.Second)
		listener, lErr = listenLocalPlayerHTTP(canonicalPort)
		if lErr != nil {
			appendLog("Local listener unavailable")
			if options.Headless {
				fmt.Fprintln(os.Stderr, lErr)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	appendLog(fmt.Sprintf("Listening on %s", listener.Addr()))

	selectedPort := listener.Addr().(*net.TCPAddr).Port

	// 3. Modo Headless (testes E2E): inicializa cliente BitTorrent de forma síncrona antes de sinalizar listening
	if options.Headless {
		appendLog("Initializing torrent client...")
		cl, err := initTorrentClientWithOptions(options)
		if err != nil {
			appendLog("Torrent client unavailable")
			listener.Close()
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		swarmMu.Lock()
		torrentClient = cl
		swarmMu.Unlock()
		defer func() {
			swarmMu.RLock()
			fn := shutdownTorrentClient
			swarmMu.RUnlock()
			if fn != nil {
				fn()
			}
		}()
		go startStatsTracker()
		appendLog("Torrent client initialized successfully")
		json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "listening", "port": selectedPort})
		ensureGlobalHubRunning()
		startWSTelemetryLoop()
		startHTTPServer(selectedPort, listener)
		return
	}

	// 4. Modo Desktop GUI: abre a janela nativa imediatamente e inicializa o cache P2P em segundo plano
	readyCh := make(chan struct{})
	torrentReadyMu.Lock()
	torrentReadyCh = readyCh
	torrentReadyMu.Unlock()

	swarmMu.Lock()
	currentActiveState = serviceStateInitializingP2P
	currentActiveTitle = ""
	swarmMu.Unlock()

	defer func() {
		swarmMu.RLock()
		fn := shutdownTorrentClient
		swarmMu.RUnlock()
		if fn != nil {
			fn()
		}
	}()

	go func() {
		appendLog("Initializing torrent client...")
		cl, err := initTorrentClientWithOptions(options)
		swarmMu.Lock()
		if err == nil {
			torrentClient = cl
			if playbackGeneration == 0 {
				currentActiveState = serviceStateIdle
				currentActiveTitle = ""
			}
		} else if playbackGeneration == 0 {
			currentActiveState = serviceStateBitTorrentUnavailable
			currentActiveTitle = ""
		}
		swarmMu.Unlock()
		close(readyCh)
		if err == nil {
			go startStatsTracker()
			appendLog("Torrent client initialized successfully")
		} else {
			appendLog("Torrent client unavailable")
		}
	}()

	// 5. Inicia o servidor HTTP de streaming sequencial em segundo plano
	go func() {
		appendLog("Starting HTTP streaming server...")
		ensureGlobalHubRunning()
		startWSTelemetryLoop()
		startHTTPServer(selectedPort, listener)
	}()

	// 6. Executa a interface nativa e loop de eventos Win32/Tray na thread principal imediatamente
	appendLog("Calling initNativeWindow...")
	initNativeWindow(selectedPort)
	appendLog("Main exiting normally")
}
