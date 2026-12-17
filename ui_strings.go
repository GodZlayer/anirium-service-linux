package main

import (
	"encoding/json"
	"strings"
)

const (
	serviceStateIdle                  = "idle"
	serviceStateInitializingP2P       = "initializing_p2p"
	serviceStateBitTorrentUnavailable = "bittorrent_unavailable"
	serviceMixDurationCompatible      = "compatible"
)

// ServiceUIStrings holds every user-facing text rendered or returned by
// anirium-service so that zero prose is hardcoded in Go logic or UI state.
type ServiceUIStrings struct {
	Locale    string
	Inspector inspectorUIStrings

	// Native window & tray
	WindowTitleFormat        string
	HeaderTitleFormat        string
	TrayTooltipFormat        string
	TrayOpen                 string
	TrayExit                 string
	MinimizeToTray           string
	StatusAuthorizedRequired string
	LocalAPIFormat           string
	LocalNetworkFormat       string

	// Telemetry labels & formats
	LabelTotalDownload      string
	LabelTotalUpload        string
	LabelPeersAndScreens    string
	PeersAndScreensFormat   string
	LabelActiveMix          string
	LabelCompatibility      string
	DurationQualitiesFormat string
	AudiosSubtitlesFormat   string
	LabelActiveLinksFormat  string
	NoActiveMagnets         string

	// Semantic state labels (resolved from delta state codes)
	StateIdle                  string
	StateInitializingP2P       string
	StateBitTorrentUnavailable string
	MixDurationCompatible      string

	// Add-on discovery & config proxy user-facing texts
	AddonErrInvalidManifestURL     string
	AddonErrHTTPSOnly              string
	AddonErrInvalidConfigURL       string
	AddonErrOpenLocalSession       string
	AddonErrConfigPageLoadFailed   string
	AddonConfigCapturedTitle       string
	AddonConfigCapturedSubtitle    string
	AddonDescExternalSubtitles     string
	AddonDescP2PRSS                string
	AddonErrBuildRequest           string
	AddonErrConnectFailed          string
	AddonErrInvalidRedirect        string
	AddonErrInvalidStremioManifest string
}

// ServiceUIDelta holds all dynamic service telemetry and state as pure data
// (no pre-localized prose), separated from ServiceUIStrings.
type ServiceUIDelta struct {
	Inspector       *inspectorData `json:"inspector,omitempty"`
	Locale          string         `json:"locale"`
	Version         string         `json:"version"`
	Port            int            `json:"port"`
	LanURL          string         `json:"lanUrl,omitempty"`
	Peers           int            `json:"peers"`
	ActiveSessions  int            `json:"activeSessions"`
	UploadRate      string         `json:"uploadRate"`
	DownloadRate    string         `json:"downloadRate"`
	TotalDownloaded string         `json:"totalDownloaded"`
	TotalUploaded   string         `json:"totalUploaded"`
	ActiveState     string         `json:"activeState"`
	ActiveTitle     string         `json:"activeTitle,omitempty"`
	MixDuration     string         `json:"mixDuration"`
	MixQualities    []string       `json:"mixQualities,omitempty"`
	MixAudios       []string       `json:"mixAudios,omitempty"`
	MixSubtitles    []string       `json:"mixSubtitles,omitempty"`
	ActiveLinks     []string       `json:"activeLinks,omitempty"`
}

func (d ServiceUIDelta) Digest() string {
	encoded, _ := json.Marshal(d)
	return string(encoded)
}

func (d ServiceUIDelta) ResolvedActiveTitle(s ServiceUIStrings) string {
	if title := strings.TrimSpace(d.ActiveTitle); title != "" {
		return title
	}
	switch d.ActiveState {
	case serviceStateInitializingP2P:
		return s.StateInitializingP2P
	case serviceStateBitTorrentUnavailable:
		return s.StateBitTorrentUnavailable
	default:
		return s.StateIdle
	}
}

func (d ServiceUIDelta) ResolvedMixDuration(s ServiceUIStrings) string {
	dur := strings.TrimSpace(d.MixDuration)
	if dur == "" || dur == serviceMixDurationCompatible {
		return s.MixDurationCompatible
	}
	return dur
}

var serviceUIDictionary = map[string]ServiceUIStrings{
	"pt-BR": {
		Locale:                         "pt-BR",
		WindowTitleFormat:              "Anirium Service %s",
		HeaderTitleFormat:              "Anirium+ Service %s",
		TrayTooltipFormat:              "Anirium Player Pro • Serviço Ativo (Porta %d)",
		TrayOpen:                       "Abrir Anirium Player Pro",
		TrayExit:                       "Encerrar Serviço",
		MinimizeToTray:                 "Minimizar para a Bandeja",
		StatusAuthorizedRequired:       "● Serviço local — autorização Anirium+ obrigatória",
		LocalAPIFormat:                 "API local: http://127.0.0.1:%d",
		LocalNetworkFormat:             "Rede local: %s",
		LabelTotalDownload:             "CONSUMO TOTAL (DOWNLOAD)",
		LabelTotalUpload:               "CONSUMO TOTAL (UPLOAD/FAIRNESS)",
		LabelPeersAndScreens:           "REDE DE PEERS E TELAS DA CASA",
		PeersAndScreensFormat:          "%d peers ativos no swarm • %d tela(s) local(is) em streaming",
		LabelActiveMix:                 "MIX MULTIMAGNÉTICO (PLAYER PRO)",
		LabelCompatibility:             "COMPATIBILIDADE E FAIXAS UNIFICADAS",
		DurationQualitiesFormat:        "Duração: %s | Qualidades: %s",
		AudiosSubtitlesFormat:          "Áudios: %s | Legendas: %s",
		LabelActiveLinksFormat:         "FONTES / MAGNETS NO MIX (%d)",
		NoActiveMagnets:                "Nenhum magnet ativo no momento",
		StateIdle:                      "Aguardando reprodução no Player Pro...",
		StateInitializingP2P:           "Inicializando cache P2P...",
		StateBitTorrentUnavailable:     "Cliente BitTorrent indisponível",
		MixDurationCompatible:          "Compatível",
		AddonErrInvalidManifestURL:     "URL do manifesto inválida.",
		AddonErrHTTPSOnly:              "Apenas add-ons HTTPS são permitidos.",
		AddonErrInvalidConfigURL:       "URL de configuração inválida.",
		AddonErrOpenLocalSession:       "Falha ao abrir sessão local: %w",
		AddonErrConfigPageLoadFailed:   "Não foi possível carregar a página de configuração do add-on.",
		AddonConfigCapturedTitle:       "Configuração capturada",
		AddonConfigCapturedSubtitle:    "Validando e instalando add-on no Anirium...",
		AddonDescExternalSubtitles:     "Busca de legendas externas por títulos/episódio via URL parametrizada.",
		AddonDescP2PRSS:                "Busca P2P por títulos e episódio via Feed RSS parametrizado.",
		AddonErrBuildRequest:           "Falha ao montar requisição.",
		AddonErrConnectFailed:          "Não foi possível conectar ao add-on.",
		AddonErrInvalidRedirect:        "Redirecionamento inválido do add-on.",
		AddonErrInvalidStremioManifest: "O endereço não retornou um manifesto Stremio válido.",
	},
	"en-US": {
		Locale:                         "en-US",
		WindowTitleFormat:              "Anirium Service %s",
		HeaderTitleFormat:              "Anirium+ Service %s",
		TrayTooltipFormat:              "Anirium Player Pro • Active Service (Port %d)",
		TrayOpen:                       "Open Anirium Player Pro",
		TrayExit:                       "Stop Service",
		MinimizeToTray:                 "Minimize to Tray",
		StatusAuthorizedRequired:       "● Local service — Anirium+ authorization required",
		LocalAPIFormat:                 "Local API: http://127.0.0.1:%d",
		LocalNetworkFormat:             "Local network: %s",
		LabelTotalDownload:             "TOTAL USAGE (DOWNLOAD)",
		LabelTotalUpload:               "TOTAL USAGE (UPLOAD/FAIRNESS)",
		LabelPeersAndScreens:           "PEER NETWORK & LOCAL SCREENS",
		PeersAndScreensFormat:          "%d active swarm peers • %d local screen(s) streaming",
		LabelActiveMix:                 "MULTI-MAGNET MIX (PLAYER PRO)",
		LabelCompatibility:             "COMPATIBILITY & UNIFIED TRACKS",
		DurationQualitiesFormat:        "Duration: %s | Qualities: %s",
		AudiosSubtitlesFormat:          "Audio: %s | Subtitles: %s",
		LabelActiveLinksFormat:         "SOURCES / MAGNETS IN MIX (%d)",
		NoActiveMagnets:                "No active magnets right now",
		StateIdle:                      "Waiting for playback in Player Pro...",
		StateInitializingP2P:           "Initializing P2P cache...",
		StateBitTorrentUnavailable:     "BitTorrent client unavailable",
		MixDurationCompatible:          "Compatible",
		AddonErrInvalidManifestURL:     "Invalid manifest URL.",
		AddonErrHTTPSOnly:              "Only HTTPS add-ons are allowed.",
		AddonErrInvalidConfigURL:       "Invalid configuration URL.",
		AddonErrOpenLocalSession:       "Failed to open local session: %w",
		AddonErrConfigPageLoadFailed:   "Could not load the add-on configuration page.",
		AddonConfigCapturedTitle:       "Configuration captured",
		AddonConfigCapturedSubtitle:    "Validating and installing add-on in Anirium...",
		AddonDescExternalSubtitles:     "External subtitle search by title/episode via parameterized URL.",
		AddonDescP2PRSS:                "P2P search by title and episode via parameterized RSS feed.",
		AddonErrBuildRequest:           "Failed to build request.",
		AddonErrConnectFailed:          "Could not connect to the add-on.",
		AddonErrInvalidRedirect:        "Invalid add-on redirect.",
		AddonErrInvalidStremioManifest: "The address did not return a valid Stremio manifest.",
	},
	"ja-JP": {
		Locale:                         "ja-JP",
		WindowTitleFormat:              "Anirium Service %s",
		HeaderTitleFormat:              "Anirium+ Service %s",
		TrayTooltipFormat:              "Anirium Player Pro • サービス稼働中 (ポート %d)",
		TrayOpen:                       "Anirium Player Pro を開く",
		TrayExit:                       "サービスを終了",
		MinimizeToTray:                 "トレイに最小化",
		StatusAuthorizedRequired:       "● ローカルサービス — Anirium+ 認証が必要です",
		LocalAPIFormat:                 "ローカル API: http://127.0.0.1:%d",
		LocalNetworkFormat:             "ローカルネットワーク: %s",
		LabelTotalDownload:             "合計使用量 (ダウンロード)",
		LabelTotalUpload:               "合計使用量 (アップロード/フェアネス)",
		LabelPeersAndScreens:           "ピアネットワークとローカル画面",
		PeersAndScreensFormat:          "スウォーム内のアクティブピア %d 件 • ストリーミング中のローカル画面 %d 台",
		LabelActiveMix:                 "マルチマグネットミックス (PLAYER PRO)",
		LabelCompatibility:             "互換性と統合トラック",
		DurationQualitiesFormat:        "再生時間: %s | 画質: %s",
		AudiosSubtitlesFormat:          "音声: %s | 字幕: %s",
		LabelActiveLinksFormat:         "ミックス内のソース / マグネット (%d)",
		NoActiveMagnets:                "現在アクティブなマグネットはありません",
		StateIdle:                      "Player Pro での再生を待機中...",
		StateInitializingP2P:           "P2P キャッシュを初期化中...",
		StateBitTorrentUnavailable:     "BitTorrent クライアントが利用できません",
		MixDurationCompatible:          "互換あり",
		AddonErrInvalidManifestURL:     "無効なマニフェスト URL です。",
		AddonErrHTTPSOnly:              "HTTPS アドオンのみ許可されています。",
		AddonErrInvalidConfigURL:       "無効な設定 URL です。",
		AddonErrOpenLocalSession:       "ローカルセッションを開始できませんでした: %w",
		AddonErrConfigPageLoadFailed:   "アドオンの設定ページを読み込めませんでした。",
		AddonConfigCapturedTitle:       "設定を取得しました",
		AddonConfigCapturedSubtitle:    "Anirium でアドオンを検証してインストールしています...",
		AddonDescExternalSubtitles:     "パラメータ付き URL によるタイトル・エピソード別の外部字幕検索。",
		AddonDescP2PRSS:                "パラメータ付き RSS フィードによるタイトル・エピソード別の P2P 検索。",
		AddonErrBuildRequest:           "リクエストの作成に失敗しました。",
		AddonErrConnectFailed:          "アドオンに接続できませんでした。",
		AddonErrInvalidRedirect:        "アドオンからの無効なリダイレクトです。",
		AddonErrInvalidStremioManifest: "有効な Stremio マニフェストが返されませんでした。",
	},
	"es-ES": {
		Locale:                         "es-ES",
		WindowTitleFormat:              "Anirium Service %s",
		HeaderTitleFormat:              "Anirium+ Service %s",
		TrayTooltipFormat:              "Anirium Player Pro • Servicio Activo (Puerto %d)",
		TrayOpen:                       "Abrir Anirium Player Pro",
		TrayExit:                       "Detener Servicio",
		MinimizeToTray:                 "Minimizar a la bandeja",
		StatusAuthorizedRequired:       "● Servicio local — autorización Anirium+ obligatoria",
		LocalAPIFormat:                 "API local: http://127.0.0.1:%d",
		LocalNetworkFormat:             "Red local: %s",
		LabelTotalDownload:             "CONSUMO TOTAL (DESCARGA)",
		LabelTotalUpload:               "CONSUMO TOTAL (SUBIDA/FAIRNESS)",
		LabelPeersAndScreens:           "RED DE PEERS Y PANTALLAS LOCALES",
		PeersAndScreensFormat:          "%d peers activos en el swarm • %d pantalla(s) local(es) en streaming",
		LabelActiveMix:                 "MEZCLA MULTIMAGNET (PLAYER PRO)",
		LabelCompatibility:             "COMPATIBILIDAD Y PISTAS UNIFICADAS",
		DurationQualitiesFormat:        "Duración: %s | Calidades: %s",
		AudiosSubtitlesFormat:          "Audios: %s | Subtítulos: %s",
		LabelActiveLinksFormat:         "FUENTES / MAGNETS EN LA MEZCLA (%d)",
		NoActiveMagnets:                "Ningún magnet activo por el momento",
		StateIdle:                      "Esperando reproducción en Player Pro...",
		StateInitializingP2P:           "Inicializando caché P2P...",
		StateBitTorrentUnavailable:     "Cliente BitTorrent no disponible",
		MixDurationCompatible:          "Compatible",
		AddonErrInvalidManifestURL:     "URL de manifiesto inválida.",
		AddonErrHTTPSOnly:              "Solo se permiten complementos HTTPS.",
		AddonErrInvalidConfigURL:       "URL de configuración inválida.",
		AddonErrOpenLocalSession:       "No se pudo abrir la sesión local: %w",
		AddonErrConfigPageLoadFailed:   "No se pudo cargar la página de configuración del complemento.",
		AddonConfigCapturedTitle:       "Configuración capturada",
		AddonConfigCapturedSubtitle:    "Validando e instalando el complemento en Anirium...",
		AddonDescExternalSubtitles:     "Búsqueda de subtítulos externos por título/episodio mediante URL parametrizada.",
		AddonDescP2PRSS:                "Búsqueda P2P por título y episodio mediante feed RSS parametrizado.",
		AddonErrBuildRequest:           "Error al crear la solicitud.",
		AddonErrConnectFailed:          "No se pudo conectar al complemento.",
		AddonErrInvalidRedirect:        "Redirección inválida del complemento.",
		AddonErrInvalidStremioManifest: "La dirección no devolvió un manifiesto Stremio válido.",
	},
	"fr-FR": {
		Locale:                         "fr-FR",
		WindowTitleFormat:              "Anirium Service %s",
		HeaderTitleFormat:              "Anirium+ Service %s",
		TrayTooltipFormat:              "Anirium Player Pro • Service Actif (Port %d)",
		TrayOpen:                       "Ouvrir Anirium Player Pro",
		TrayExit:                       "Arrêter le service",
		MinimizeToTray:                 "Réduire dans la barre",
		StatusAuthorizedRequired:       "● Service local — autorisation Anirium+ requise",
		LocalAPIFormat:                 "API locale : http://127.0.0.1:%d",
		LocalNetworkFormat:             "Réseau local : %s",
		LabelTotalDownload:             "CONSOMMATION TOTALE (TÉLÉCHARGEMENT)",
		LabelTotalUpload:               "CONSOMMATION TOTALE (ENVOI/FAIRNESS)",
		LabelPeersAndScreens:           "RÉSEAU DE PAIRS ET ÉCRANS LOCAUX",
		PeersAndScreensFormat:          "%d pairs actifs dans le swarm • %d écran(s) local(aux) en streaming",
		LabelActiveMix:                 "MIX MULTI-MAGNET (PLAYER PRO)",
		LabelCompatibility:             "COMPATIBILITÉ ET PISTES UNIFIÉES",
		DurationQualitiesFormat:        "Durée : %s | Qualités : %s",
		AudiosSubtitlesFormat:          "Audios : %s | Sous-titres : %s",
		LabelActiveLinksFormat:         "SOURCES / MAGNETS DANS LE MIX (%d)",
		NoActiveMagnets:                "Aucun magnet actif pour le moment",
		StateIdle:                      "En attente de lecture dans Player Pro...",
		StateInitializingP2P:           "Initialisation du cache P2P...",
		StateBitTorrentUnavailable:     "Client BitTorrent indisponible",
		MixDurationCompatible:          "Compatible",
		AddonErrInvalidManifestURL:     "URL du manifeste invalide.",
		AddonErrHTTPSOnly:              "Seuls les modules HTTPS sont autorisés.",
		AddonErrInvalidConfigURL:       "URL de configuration invalide.",
		AddonErrOpenLocalSession:       "Impossible d'ouvrir la session locale : %w",
		AddonErrConfigPageLoadFailed:   "Impossible de charger la page de configuration du module.",
		AddonConfigCapturedTitle:       "Configuration capturée",
		AddonConfigCapturedSubtitle:    "Validation et installation du module dans Anirium...",
		AddonDescExternalSubtitles:     "Recherche de sous-titres externes par titre/épisode via URL paramétrée.",
		AddonDescP2PRSS:                "Recherche P2P par titre et épisode via flux RSS paramétré.",
		AddonErrBuildRequest:           "Échec de la création de la requête.",
		AddonErrConnectFailed:          "Impossible de se connecter au module.",
		AddonErrInvalidRedirect:        "Redirection invalide du module.",
		AddonErrInvalidStremioManifest: "L'adresse n'a pas renvoyé un manifeste Stremio valide.",
	},
	"de-DE": {
		Locale:                         "de-DE",
		WindowTitleFormat:              "Anirium Service %s",
		HeaderTitleFormat:              "Anirium+ Service %s",
		TrayTooltipFormat:              "Anirium Player Pro • Dienst aktiv (Port %d)",
		TrayOpen:                       "Anirium Player Pro öffnen",
		TrayExit:                       "Dienst beenden",
		MinimizeToTray:                 "In den Infobereich minimieren",
		StatusAuthorizedRequired:       "● Lokaler Dienst — Anirium+ Autorisierung erforderlich",
		LocalAPIFormat:                 "Lokale API: http://127.0.0.1:%d",
		LocalNetworkFormat:             "Lokales Netzwerk: %s",
		LabelTotalDownload:             "GESAMTVERBRAUCH (DOWNLOAD)",
		LabelTotalUpload:               "GESAMTVERBRAUCH (UPLOAD/FAIRNESS)",
		LabelPeersAndScreens:           "PEER-NETZWERK & LOKALE BILDSCHIRME",
		PeersAndScreensFormat:          "%d aktive Swarm-Peers • %d lokale(r) Bildschirm(e) im Stream",
		LabelActiveMix:                 "MULTI-MAGNET-MIX (PLAYER PRO)",
		LabelCompatibility:             "KOMPATIBILITÄT & VEREINTE SPUREN",
		DurationQualitiesFormat:        "Dauer: %s | Qualitäten: %s",
		AudiosSubtitlesFormat:          "Audio: %s | Untertitel: %s",
		LabelActiveLinksFormat:         "QUELLEN / MAGNETS IM MIX (%d)",
		NoActiveMagnets:                "Derzeit keine aktiven Magnets",
		StateIdle:                      "Warte auf Wiedergabe in Player Pro...",
		StateInitializingP2P:           "P2P-Cache wird initialisiert...",
		StateBitTorrentUnavailable:     "BitTorrent-Client nicht verfügbar",
		MixDurationCompatible:          "Kompatibel",
		AddonErrInvalidManifestURL:     "Ungültige Manifest-URL.",
		AddonErrHTTPSOnly:              "Nur HTTPS-Add-ons sind erlaubt.",
		AddonErrInvalidConfigURL:       "Ungültige Konfigurations-URL.",
		AddonErrOpenLocalSession:       "Lokale Sitzung konnte nicht geöffnet werden: %w",
		AddonErrConfigPageLoadFailed:   "Die Konfigurationsseite des Add-ons konnte nicht geladen werden.",
		AddonConfigCapturedTitle:       "Konfiguration erfasst",
		AddonConfigCapturedSubtitle:    "Add-on wird in Anirium validiert und installiert...",
		AddonDescExternalSubtitles:     "Externe Untertitelsuche nach Titel/Episode über parametrisierte URL.",
		AddonDescP2PRSS:                "P2P-Suche nach Titel und Episode über parametrisierten RSS-Feed.",
		AddonErrBuildRequest:           "Anfrage konnte nicht erstellt werden.",
		AddonErrConnectFailed:          "Verbindung zum Add-on fehlgeschlagen.",
		AddonErrInvalidRedirect:        "Ungültige Weiterleitung des Add-ons.",
		AddonErrInvalidStremioManifest: "Die Adresse hat kein gültiges Stremio-Manifest zurückgegeben.",
	},
}

func normalizeServiceLocale(raw string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "_", "-"))
	if trimmed == "" {
		return "en-US"
	}
	for code := range serviceUIDictionary {
		if strings.EqualFold(code, trimmed) {
			return code
		}
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "pt"):
		return "pt-BR"
	case strings.HasPrefix(lower, "en"):
		return "en-US"
	case strings.HasPrefix(lower, "ja"):
		return "ja-JP"
	case strings.HasPrefix(lower, "es"):
		return "es-ES"
	case strings.HasPrefix(lower, "fr"):
		return "fr-FR"
	case strings.HasPrefix(lower, "de"):
		return "de-DE"
	default:
		return "en-US"
	}
}

func currentServiceLocaleLocked() string {
	if strings.TrimSpace(currentActiveLocale) == "" {
		return "pt-BR"
	}
	return normalizeServiceLocale(currentActiveLocale)
}

func currentServiceLocale() string {
	swarmMu.RLock()
	locale := currentServiceLocaleLocked()
	swarmMu.RUnlock()
	return locale
}

func serviceUIStringsForLocale(locale string) ServiceUIStrings {
	normalized := normalizeServiceLocale(locale)
	if s, ok := serviceUIDictionary[normalized]; ok {
		s.Inspector = inspectorDictionaries[normalized]
		return s
	}
	s := serviceUIDictionary["en-US"]
	s.Inspector = inspectorDictionaries["en-US"]
	return s
}

func currentServiceUIStrings() ServiceUIStrings {
	return serviceUIStringsForLocale(currentServiceLocale())
}

func setServiceLocale(raw string) string {
	normalized := normalizeServiceLocale(raw)
	swarmMu.Lock()
	changed := currentActiveLocale != normalized
	currentActiveLocale = normalized
	swarmMu.Unlock()
	if changed {
		refreshNativeWindowLocale()
	}
	return normalized
}

func snapshotServiceUIDeltaLocked() ServiceUIDelta {
	linksCopy := make([]string, len(activeLinks))
	copy(linksCopy, activeLinks)
	qualitiesCopy := make([]string, len(currentMixQualities))
	copy(qualitiesCopy, currentMixQualities)
	audiosCopy := make([]string, len(currentMixAudios))
	copy(audiosCopy, currentMixAudios)
	subsCopy := make([]string, len(currentMixSubs))
	copy(subsCopy, currentMixSubs)

	return ServiceUIDelta{
		Locale:          currentServiceLocaleLocked(),
		Version:         visibleServiceVersion(),
		Port:            globalPort,
		LanURL:          formatLANServiceURL(detectPrimaryLANIPv4(), globalPort),
		Peers:           connectedPeers,
		ActiveSessions:  len(activeSessions),
		UploadRate:      uploadRateStr,
		DownloadRate:    downloadRateStr,
		TotalDownloaded: totalDownloadedStr,
		TotalUploaded:   totalUploadedStr,
		ActiveState:     currentActiveState,
		ActiveTitle:     currentActiveTitle,
		MixDuration:     currentMixDuration,
		MixQualities:    qualitiesCopy,
		MixAudios:       audiosCopy,
		MixSubtitles:    subsCopy,
		ActiveLinks:     linksCopy,
	}
}

func snapshotServiceUIDelta() ServiceUIDelta {
	swarmMu.RLock()
	delta := snapshotServiceUIDeltaLocked()
	swarmMu.RUnlock()
	return delta
}
