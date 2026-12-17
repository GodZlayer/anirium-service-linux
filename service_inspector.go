package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func inspectorSafeText(value string) string {
	lower := strings.ToLower(value)
	for _, marker := range []string{"://", "magnet:?", "token=", "ticket=", "apikey=", "api_key="} {
		if strings.Contains(lower, marker) {
			return ""
		}
	}
	return value
}
func inspectorSafeStrings(values []string) []string {
	var safe []string
	for _, value := range values {
		if value = inspectorSafeText(value); value != "" {
			safe = append(safe, value)
		}
	}
	return safe
}

type inspectorConnection struct {
	ID                 string                    `json:"id"`
	AccountID          string                    `json:"accountId"`
	Type               string                    `json:"type"`
	State              string                    `json:"state"`
	Generation         uint64                    `json:"generation"`
	Title              string                    `json:"title,omitempty"`
	Season             int                       `json:"season,omitempty"`
	Episode            int                       `json:"episode,omitempty"`
	Identity           catalogPlaybackIdentity   `json:"identity"`
	InstalledAddonIDs  []string                  `json:"installedAddonIds,omitempty"`
	AuthorizedAddonIDs []string                  `json:"authorizedAddonIds,omitempty"`
	Searches           []inspectorProviderSearch `json:"searches,omitempty"`
	Playback           *inspectorPlaybackState   `json:"playback,omitempty"`
}

type inspectorPlaybackState struct {
	Position      float64 `json:"position"`
	Quality       string  `json:"quality,omitempty"`
	Audio         string  `json:"audio,omitempty"`
	BufferSeconds float64 `json:"bufferSeconds"`
}

// Snapshot account associations through existing playback grants without changing session state.
func (m *SessionManager) inspectorConnections() []inspectorConnection {
	type entry struct {
		id, ticket string
		generation uint64
		identity   catalogPlaybackIdentity
		playback   playbackSessionState
	}
	m.mu.RLock()
	entries := make([]entry, 0, len(m.slots))
	for _, slot := range m.slots {
		slot.mu.RLock()
		if !slot.Closed {
			identity, _ := slot.CatalogIdentity.(catalogPlaybackIdentity)
			entries = append(entries, entry{id: slot.ID, ticket: slot.Ticket, generation: slot.Generation, identity: identity, playback: slot.SessionState})
		}
		slot.mu.RUnlock()
	}
	m.mu.RUnlock()
	grantMu.Lock()
	connections := make([]inspectorConnection, 0, len(entries))
	for _, e := range entries {
		grant, ok := grants[e.ticket]
		if !ok || time.Now().After(grant.expires) {
			continue
		}
		account := inspectorSafeText(strings.TrimSpace(grant.account))
		if account == "" {
			continue
		}
		connection := inspectorConnection{ID: e.id, AccountID: account, Type: "player", State: "active", Generation: e.generation, Identity: e.identity}
		if e.playback.Revision > 0 && e.playback.Generation == e.generation {
			connection.Playback = &inspectorPlaybackState{Position: e.playback.Position, Quality: inspectorSafeText(e.playback.Quality), Audio: inspectorSafeText(e.playback.Audio), BufferSeconds: e.playback.BufferSeconds}
		}
		connections = append(connections, connection)
	}
	grantMu.Unlock()
	sort.Slice(connections, func(i, j int) bool { return connections[i].ID < connections[j].ID })
	return connections
}

type inspectorSource struct {
	ID         string                 `json:"id"`
	InfoHash   string                 `json:"infoHash,omitempty"`
	FileName   string                 `json:"fileName,omitempty"`
	Titles     []string               `json:"titles,omitempty"`
	AddonIDs   []string               `json:"addonIds,omitempty"`
	Discovered bool                   `json:"discovered"`
	Validated  bool                   `json:"validated"`
	Available  bool                   `json:"available"`
	Streams    []inspectorMediaStream `json:"streams,omitempty"`
}

type inspectorMediaStream struct {
	Index    int    `json:"index"`
	Type     string `json:"type"`
	Codec    string `json:"codec,omitempty"`
	Language string `json:"language,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Channels int    `json:"channels,omitempty"`
}

// inspectorResource describes the currently active shared generation. Its
// measurements are not attributed to a particular player connection.
type inspectorResource struct {
	Generation        uint64                  `json:"generation"`
	DiscoveryComplete bool                    `json:"discoveryComplete"`
	Sources           []inspectorSource       `json:"sources"`
	Qualities         []string                `json:"qualities,omitempty"`
	Audios            []string                `json:"audios,omitempty"`
	Subtitles         []string                `json:"subtitles,omitempty"`
	Window            *inspectorWindow        `json:"window,omitempty"`
	Playback          *inspectorPlaybackState `json:"playback,omitempty"`
	AudioCandidates   []inspectorTrack        `json:"audioCandidates,omitempty"`
	SubtitleTracks    []inspectorTrack        `json:"subtitleTracks,omitempty"`
}

type inspectorWindow struct {
	Status            string           `json:"status"`
	Quality           string           `json:"quality,omitempty"`
	Start             float64          `json:"start"`
	Duration          float64          `json:"duration"`
	DeliveredDuration float64          `json:"deliveredDuration"`
	EpisodeDuration   float64          `json:"episodeDuration"`
	CacheBytes        int64            `json:"cacheBytes"`
	VideoSourceID     string           `json:"videoSourceId,omitempty"`
	AudioTracks       []inspectorTrack `json:"audioTracks,omitempty"`
	SubtitleTrack     *inspectorTrack  `json:"subtitleTrack,omitempty"`
}

type inspectorTrack struct {
	ID       string   `json:"id"`
	Language string   `json:"language"`
	SourceID string   `json:"sourceId,omitempty"`
	Selected bool     `json:"selected"`
	AddonIDs []string `json:"addonIds,omitempty"`
	Codec    string   `json:"codec,omitempty"`
	Channels int      `json:"channels,omitempty"`
}

type inspectorSnapshot struct {
	Delta ServiceUIDelta `json:"delta"`
}

type inspectorTheme struct {
	Name   string `json:"name,omitempty"`
	BG     string `json:"bg,omitempty"`
	Card   string `json:"card,omitempty"`
	Sub    string `json:"sub,omitempty"`
	Gold   string `json:"gold,omitempty"`
	Text   string `json:"text,omitempty"`
	Muted  string `json:"muted,omitempty"`
	Green  string `json:"green,omitempty"`
	Border string `json:"border,omitempty"`
}

type inspectorSiteUser struct {
	AccountID   string    `json:"accountId"`
	DisplayName string    `json:"displayName"`
	AvatarURL   string    `json:"avatarUrl,omitempty"`
	DeviceID    string    `json:"deviceId,omitempty"`
	LastSeen    time.Time `json:"-"`
}

func inspectorSafeAvatarURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	for _, secret := range []string{"token=", "ticket=", "apikey=", "api_key=", "auth="} {
		if strings.Contains(lower, secret) {
			return ""
		}
	}
	return trimmed
}

var (
	siteContextMu    sync.RWMutex
	siteConnectedMap = map[string]inspectorSiteUser{}
	siteActiveTheme  inspectorTheme
)

func upsertSiteContext(accountID, displayName, avatarURL, deviceID, locale string, theme inspectorTheme) {
	if strings.TrimSpace(locale) != "" {
		applied := setServiceLocale(locale)
		broadcastWSEvent("locale_changed", map[string]interface{}{"locale": applied})
	}
	siteContextMu.Lock()
	if theme.BG != "" || theme.Card != "" || theme.Gold != "" || theme.Text != "" {
		siteActiveTheme = theme
		broadcastWSEvent("theme_changed", theme)
	}
	acc := inspectorSafeText(strings.TrimSpace(accountID))
	if acc != "" {
		name := inspectorSafeText(strings.TrimSpace(displayName))
		if name == "" {
			name = acc
		}
		siteConnectedMap[acc] = inspectorSiteUser{
			AccountID:   acc,
			DisplayName: name,
			AvatarURL:   inspectorSafeAvatarURL(avatarURL),
			DeviceID:    inspectorSafeText(strings.TrimSpace(deviceID)),
			LastSeen:    time.Now(),
		}
	}
	siteContextMu.Unlock()
}

func snapshotSiteUsersAndTheme() ([]inspectorSiteUser, inspectorTheme) {
	siteContextMu.RLock()
	defer siteContextMu.RUnlock()
	cutoff := time.Now().Add(-90 * time.Second)
	users := make([]inspectorSiteUser, 0, len(siteConnectedMap))
	for _, u := range siteConnectedMap {
		if u.LastSeen.After(cutoff) {
			users = append(users, u)
		}
	}
	sort.Slice(users, func(i, j int) bool { return users[i].AccountID < users[j].AccountID })
	return users, siteActiveTheme
}

type inspectorData struct {
	Users       []inspectorSiteUser   `json:"users,omitempty"`
	Theme       inspectorTheme        `json:"theme,omitempty"`
	Connections []inspectorConnection `json:"connections"`
	Resource    inspectorResource     `json:"resource"`
	LogFailures uint64                `json:"logFailures"`
}

func inspectorSourceID(value string) string {
	source := resolveMediaSource(value)
	underlying := source.Magnet
	if underlying == "" {
		underlying = value
	}
	identity := underlying
	if hash, ok := normalizedMagnetHash(underlying); ok {
		identity = "torrent:" + hash
		if uri, err := url.Parse(underlying); err == nil {
			if file := canonicalFileSelection(uri.Query().Get("so")); file != "" {
				identity += "|selection:" + file
			}
		}
	}
	if source.FilePath != "" {
		identity += "|file:" + source.FilePath
	}
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])
}

func snapshotInspector() inspectorSnapshot {
	connections := globalSessionManager.inspectorConnections()
	swarmMu.RLock()
	for i := range connections {
		if connections[i].Generation == playbackGeneration {
			connections[i].Title = inspectorSafeText(currentActiveTitle)
			connections[i].Season = requestedEpisode.Season
			connections[i].Episode = requestedEpisode.Episode
		}
	}
	delta := snapshotServiceUIDeltaLocked()
	// Legacy links can contain magnet tracker URLs or direct credentials.
	delta.ActiveLinks = nil
	delta.ActiveTitle = inspectorSafeText(delta.ActiveTitle)
	delta.MixQualities = inspectorSafeStrings(delta.MixQualities)
	delta.MixAudios = inspectorSafeStrings(delta.MixAudios)
	delta.MixSubtitles = inspectorSafeStrings(delta.MixSubtitles)
	resource := inspectorResource{
		Generation: playbackGeneration, DiscoveryComplete: playbackDiscoveryComplete,
		Qualities: inspectorSafeStrings(currentMixQualities),
		Audios:    inspectorSafeStrings(currentMixAudios),
		Subtitles: inspectorSafeStrings(currentMixSubs),
	}
	if state := currentPlaybackSession; state.Generation == playbackGeneration && state.Revision > 0 {
		resource.Playback = &inspectorPlaybackState{Position: state.Position, Quality: inspectorSafeText(state.Quality), Audio: inspectorSafeText(state.Audio), BufferSeconds: state.BufferSeconds}
	}
	videoSource := ""
	var observedSources []string
	for _, candidate := range selectedAudioCandidates {
		if candidate.Source == "" {
			continue
		}
		sourceID := inspectorSourceID(candidate.Source)
		resource.AudioCandidates = append(resource.AudioCandidates, inspectorTrack{ID: sourceID + ":" + strconv.Itoa(candidate.StreamIndex), Language: inspectorSafeText(candidate.Language), SourceID: sourceID, Codec: inspectorSafeText(candidate.Codec), Channels: candidate.Channels})
		observedSources = append(observedSources, candidate.Source)
	}
	subtitleInventory := subtitleTracksLocked()
	for _, track := range subtitleInventory {
		item := inspectorTrack{ID: inspectorSafeText(track.ID), Language: inspectorSafeText(track.Language), Codec: inspectorSafeText(track.CodecName)}
		if track.Source != "" {
			item.SourceID = inspectorSourceID(track.Source)
			observedSources = append(observedSources, track.Source)
		}
		resource.SubtitleTracks = append(resource.SubtitleTracks, item)
	}
	if window := currentPlaybackWindow; window != nil {
		resource.Window = &inspectorWindow{Status: window.Status, Quality: inspectorSafeText(window.Quality), Start: window.Start,
			Duration: window.Duration, DeliveredDuration: window.DeliveredDuration, EpisodeDuration: window.EpisodeDuration, CacheBytes: window.cacheBytes}
		if video, ok := readyVariantSnapshot(window.ID + "-video"); ok {
			videoSource = video.videoSource
		}
		for _, track := range window.AudioTracks {
			if track.Status != "ready" {
				continue
			}
			item := inspectorTrack{ID: track.ID, Language: inspectorSafeText(track.Language), Selected: window.Audio != "" && track.Language == window.Audio}

			resource.Window.AudioTracks = append(resource.Window.AudioTracks, item)
		}
		if currentPlaybackSession.Generation == playbackGeneration && currentPlaybackSession.Revision > 0 && currentPlaybackSession.Subtitle != "" {
			for _, track := range subtitleInventory {
				if track.ID != currentPlaybackSession.Subtitle {
					continue
				}
				item := &inspectorTrack{ID: track.ID, Language: inspectorSafeText(track.Language), Selected: true}
				if track.Source != "" {
					item.SourceID = inspectorSourceID(track.Source)
					observedSources = append(observedSources, track.Source)
				}
				resource.Window.SubtitleTrack = item
				break
			}
		}
	}
	discovered := append([]string(nil), playbackMagnets...)
	available := append([]string(nil), activeLinks...)
	validated := make(map[string]bool, len(probedFormats))
	for source := range probedFormats {
		validated[source] = true
	}
	streams := make(map[string][]inspectorMediaStream, len(probedStreams))
	for source, entries := range probedStreams {
		for _, stream := range entries {
			if (stream.CodecType != "video" && stream.CodecType != "audio" && stream.CodecType != "subtitle") || stream.Disposition.AttachedPic != 0 {
				continue
			}
			streams[source] = append(streams[source], inspectorMediaStream{Index: stream.Index, Type: stream.CodecType, Codec: inspectorSafeText(stream.CodecName), Language: inspectorSafeText(canonicalLanguage(stream.Tags.Language)), Width: stream.Width, Height: stream.Height, Channels: stream.Channels})
		}
	}
	provenance := make(map[string]magnetProvenance, len(activeMagnetProvenance))
	for hash, origin := range activeMagnetProvenance {
		provenance[hash] = magnetProvenance{AddonIDs: inspectorSafeStrings(origin.AddonIDs), Titles: inspectorSafeStrings(origin.Titles)}
	}
	swarmMu.RUnlock()

	byID := make(map[string]*inspectorSource)
	add := func(raw string, isAvailable bool) {
		if raw == "" {
			return
		}
		source := resolveMediaSource(raw)
		underlying := source.Magnet
		if underlying == "" {
			underlying = raw
		}
		hash, _ := normalizedMagnetHash(underlying)
		id := inspectorSourceID(raw)
		item := byID[id]
		if item == nil {
			item = &inspectorSource{ID: id, InfoHash: hash}
			byID[id] = item
		}
		item.Discovered = true
		if source.FilePath != "" {
			item.FileName = inspectorSafeText(filepath.Base(source.FilePath))
		}
		item.Available = item.Available || (isAvailable && validated[raw])
		item.Validated = item.Validated || validated[raw]
		if len(streams[raw]) > 0 {
			item.Streams = append([]inspectorMediaStream(nil), streams[raw]...)
		}
		item.AddonIDs = append([]string(nil), provenance[hash].AddonIDs...)
		item.Titles = append([]string(nil), provenance[hash].Titles...)
	}
	for _, source := range discovered {
		add(source, false)
	}
	for _, source := range available {
		add(source, true)
	}
	if videoSource != "" {
		add(videoSource, true)
		resource.Window.VideoSourceID = inspectorSourceID(videoSource)
		byID[resource.Window.VideoSourceID].Available = true
	}
	for _, source := range observedSources {
		add(source, true)
	}
	byHash := make(map[string][]*inspectorSource)
	for _, source := range byID {
		if source.InfoHash != "" {
			byHash[source.InfoHash] = append(byHash[source.InfoHash], source)
		}
	}
	for _, connection := range connections {
		if connection.Generation != resource.Generation {
			continue
		}
		for _, search := range connection.Searches {
			for _, discovered := range search.Sources {
				matches := byHash[discovered.InfoHash]
				if source := byID[discovered.ID]; source != nil {
					matches = append(matches, source)
				}
				for _, source := range matches {
					if !containsString(source.AddonIDs, search.ID) {
						source.AddonIDs = append(source.AddonIDs, search.ID)
					}
				}
			}
		}
	}
	for _, source := range byID {
		sort.Strings(source.AddonIDs)
		resource.Sources = append(resource.Sources, *source)
	}
	sort.Slice(resource.Sources, func(i, j int) bool { return resource.Sources[i].ID < resource.Sources[j].ID })
	siteUsers, siteTheme := snapshotSiteUsersAndTheme()
	delta.Inspector = &inspectorData{
		Users:       siteUsers,
		Theme:       siteTheme,
		Connections: connections,
		Resource:    resource,
		LogFailures: serviceLog.failures.Load(),
	}
	return inspectorSnapshot{Delta: delta}
}
