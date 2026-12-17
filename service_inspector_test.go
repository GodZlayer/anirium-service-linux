//go:build windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/gorilla/websocket"
)

func TestInspectorMeasuresLongTextWithoutOpeningAWindow(t *testing.T) {
	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		t.Fatal("could not create memory drawing context")
	}
	defer procDeleteDC.Call(dc)
	font, _, _ := procCreateFontW.Call(16, 0, 0, 0, 400, 0, 0, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(utf16Ptr("Segoe UI"))))
	if font == 0 {
		t.Fatal("could not create test font")
	}
	defer inspectorDeleteObject.Call(font)
	oldFont, _, _ := procSelectObject.Call(dc, font)
	defer procSelectObject.Call(dc, oldFont)
	short := inspectorWrappedHeight(dc, "Short title", 120, syscall.Handle(font))
	long := inspectorWrappedHeight(dc, "A much longer title that needs several lines to remain readable", 120, syscall.Handle(font))
	if short <= 0 || long <= short {
		t.Fatalf("expected long text to require more height: short=%d long=%d", short, long)
	}
}

func TestInspectorPaintAndNavigationInMemory(t *testing.T) {
	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		t.Fatal("could not create memory drawing context")
	}
	defer procDeleteDC.Call(dc)
	bmi := BITMAPINFO{Header: BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(BITMAPINFOHEADER{})), BiWidth: 800, BiHeight: -600, BiPlanes: 1, BiBitCount: 32}}
	var bits unsafe.Pointer
	bitmap, _, _ := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == nil {
		t.Fatal("could not create memory bitmap")
	}
	defer inspectorDeleteObject.Call(bitmap)
	oldBitmap, _, _ := procSelectObject.Call(dc, bitmap)
	defer procSelectObject.Call(dc, oldBitmap)
	font, _, _ := inspectorGetStockObject.Call(17)
	if font == 0 {
		t.Fatal("could not obtain system font")
	}
	oldFont, _, _ := procSelectObject.Call(dc, font)
	defer procSelectObject.Call(dc, oldFont)
	oldBG, oldCard, oldSub, oldBorder, oldSelected := bgBrush, cardBrush, cardTelemBrush, inspectorBorderBrush, inspectorSelectedBrush
	oldTitle, oldSubtitle, oldStatus, oldValue, oldMix := fontTitle, fontSubtitle, fontStatus, fontMetricVal, fontMix
	oldView, oldWindow := inspectorView, globalHwnd
	nativeInspector.Lock()
	oldSnapshot, oldConnected := nativeInspector.snapshot, nativeInspector.connected
	nativeInspector.snapshot = inspectorSnapshot{Delta: ServiceUIDelta{Locale: "en-US", Inspector: &inspectorData{Connections: []inspectorConnection{{ID: "session-a", AccountID: "account-a", Type: "player", Title: "Example"}, {ID: "session-b", AccountID: "account-a", Type: "player", Title: "Example"}, {ID: "session-c", AccountID: "account-b", Type: "player"}}}}}
	nativeInspector.connected = true
	nativeInspector.Unlock()
	brushes := make([]uintptr, 0, 5)
	for _, color := range []string{inspectorColors.Background, inspectorColors.Container, inspectorColors.Subcontainer, inspectorColors.Border, inspectorColors.Selected} {
		brush, _, _ := procCreateSolidBrush.Call(inspectorColor(color))
		if brush == 0 {
			t.Fatal("could not create test brush")
		}
		brushes = append(brushes, brush)
	}
	bgBrush, cardBrush, cardTelemBrush, inspectorBorderBrush = syscall.Handle(brushes[0]), syscall.Handle(brushes[1]), syscall.Handle(brushes[2]), syscall.Handle(brushes[3])
	inspectorSelectedBrush = syscall.Handle(brushes[4])
	fontTitle, fontSubtitle, fontStatus, fontMetricVal, fontMix = syscall.Handle(font), syscall.Handle(font), syscall.Handle(font), syscall.Handle(font), syscall.Handle(font)
	globalHwnd = 0
	inspectorView.accountID = ""
	inspectorView.connectionID = ""
	inspectorView.scroll = 0
	inspectorView.expanded = map[string]bool{}
	inspectorView.expandDefaults = map[string]bool{}
	t.Cleanup(func() {
		nativeInspector.Lock()
		nativeInspector.snapshot, nativeInspector.connected = oldSnapshot, oldConnected
		nativeInspector.Unlock()
		bgBrush, cardBrush, cardTelemBrush, inspectorBorderBrush = oldBG, oldCard, oldSub, oldBorder
		inspectorSelectedBrush = oldSelected
		fontTitle, fontSubtitle, fontStatus, fontMetricVal, fontMix = oldTitle, oldSubtitle, oldStatus, oldValue, oldMix
		inspectorView, globalHwnd = oldView, oldWindow
		for _, brush := range brushes {
			inspectorDeleteObject.Call(brush)
		}
	})
	paint := func() { paintNativeInspector(dc, RECT{Right: 800, Bottom: 600}) }

	paint()
	modgdi32.NewProc("GdiFlush").Call()
	pixels := unsafe.Slice((*byte)(bits), 800*600*4)
	index := (35*800 + 760) * 4
	if pixels[index] != 0x1a || pixels[index+1] != 0x27 || pixels[index+2] != 0x30 {
		t.Fatalf("selected tab did not use the selected background: %x", pixels[index:index+3])
	}
	if len(inspectorView.hits) != 3 {
		t.Fatalf("expected home and two profile cards, got %d", len(inspectorView.hits))
	}
	inspectorView.hits[1].action()
	if inspectorView.accountID != "account-a" {
		t.Fatalf("profile did not select account: %q", inspectorView.accountID)
	}
	paint()
	if len(inspectorView.hits) < 6 {
		t.Fatalf("connection screen missing controls: %d", len(inspectorView.hits))
	}
	inspectorView.hits[len(inspectorView.hits)-2].action()
	if inspectorView.connectionID != "session-a" {
		t.Fatalf("connection card did not select session: %q", inspectorView.connectionID)
	}
	paint()
	if len(inspectorView.hits) < 18 {
		t.Fatalf("inspector missing navigation or telemetry containers: %d", len(inspectorView.hits))
	}
	inspectorView.hits[len(inspectorView.hits)-7].action()
	if !inspectorExpanded("video") {
		t.Fatal("video container did not expand")
	}
	inspectorView.scroll = 15
	nativeInspector.Lock()
	nativeInspector.snapshot.Delta.Inspector.Connections[0].Title = "Updated example"
	nativeInspector.Unlock()
	paint()
	if inspectorView.accountID != "account-a" || inspectorView.connectionID != "session-a" || inspectorView.scroll != 15 || !inspectorExpanded("video") {
		t.Fatal("snapshot update changed the visible selection, scroll, or expansion")
	}
	inspectorView.hits[0].action()
	if inspectorView.accountID != "" || inspectorView.connectionID != "" {
		t.Fatal("home action did not reset navigation")
	}
	paintNativeInspector(dc, RECT{Right: 320, Bottom: 300})
	if len(inspectorView.hits) != 3 {
		t.Fatalf("narrow layout lost profile controls: %d", len(inspectorView.hits))
	}
}

func TestInspectorExpansionIsIndependentForEachConnection(t *testing.T) {
	old := inspectorView
	t.Cleanup(func() { inspectorView = old })
	inspectorView.connectionID = "one"
	inspectorView.expanded = map[string]bool{}
	inspectorView.expandDefaults = map[string]bool{}
	if !inspectorExpanded("network") {
		t.Fatal("network summary should initially be expanded")
	}
	inspectorSetExpanded("video", true)
	inspectorView.connectionID = "two"
	if inspectorExpanded("video") {
		t.Fatal("expansion leaked to another connection")
	}
	inspectorSetAllExpanded(true)
	inspectorView.connectionID = "one"
	if !inspectorExpanded("video") || inspectorExpanded("audio") {
		t.Fatal("connection expansion was not preserved")
	}
	inspectorView.connectionID = "two"
	if !inspectorExpanded("audio") {
		t.Fatal("expand all was not preserved")
	}
	inspectorSetAllExpanded(false)
	if inspectorExpanded("network") {
		t.Fatal("collapse all did not close network")
	}
}

func TestInspectorNavigationPreservesSelectionAcrossUpdates(t *testing.T) {
	old := inspectorView
	t.Cleanup(func() { inspectorView = old })
	inspectorSelectAccount("account-a")
	inspectorSelectConnection("session-b")
	inspectorView.scroll = 120
	accounts := map[string][]inspectorConnection{"account-a": {{ID: "session-b"}, {ID: "session-a"}}, "account-b": {{ID: "session-c"}}}
	inspectorReconcileSelection(accounts)
	if inspectorView.accountID != "account-a" || inspectorView.connectionID != "session-b" || inspectorView.scroll != 120 {
		t.Fatalf("update changed the selected view: %+v", inspectorView)
	}
	accounts["account-a"] = []inspectorConnection{{ID: "session-a"}}
	inspectorReconcileSelection(accounts)
	if inspectorView.accountID != "account-a" || inspectorView.connectionID != "" || inspectorView.scroll != 0 {
		t.Fatalf("removed connection did not return to account: %+v", inspectorView)
	}
	delete(accounts, "account-a")
	inspectorReconcileSelection(accounts)
	if inspectorView.accountID != "" || inspectorView.connectionID != "" {
		t.Fatalf("removed account did not return home: %+v", inspectorView)
	}
}

func TestInspectorReadsExistingGrantsWithoutExposingCredentials(t *testing.T) {
	manager := newSessionManager(t.TempDir(), 4)
	ticket, err := issuePlaybackGrant("private-token", "private-device", "account-one", "session-one")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { grantMu.Lock(); delete(grants, ticket); grantMu.Unlock() })
	slot := manager.CreateOrReplace("session-one", ticket, 1)
	slot.mu.Lock()
	slot.SessionState = playbackSessionState{Generation: 1, Revision: 1, Position: 42, Quality: "720p"}
	slot.mu.Unlock()
	connections := manager.inspectorConnections()
	if len(connections) != 1 || connections[0].AccountID != "account-one" || connections[0].ID != "session-one" {
		t.Fatalf("unexpected sessions: %+v", connections)
	}
	if connections[0].Playback == nil || connections[0].Playback.Position != 42 || connections[0].Playback.Quality != "720p" {
		t.Fatalf("existing playback state was not exposed: %+v", connections[0])
	}
	encoded, err := json.Marshal(connections)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), ticket) || strings.Contains(string(encoded), "private-") {
		t.Fatal("inspector exposed a credential")
	}
}

func TestInspectorStreamRequiresSecretAndRejectsBrowserOrigins(t *testing.T) {
	server := httptest.NewServer(nativeInspectorHandler("test-secret"))
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	for _, headers := range []http.Header{
		nil,
		{"Authorization": {"Bearer wrong"}},
		{"Authorization": {"Bearer test-secret"}, "Origin": {"https://example.test"}},
	} {
		conn, response, err := websocket.DefaultDialer.Dial(url, headers)
		if conn != nil {
			conn.Close()
		}
		if err == nil || response == nil || (response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusForbidden) {
			t.Fatalf("untrusted client accepted: response=%v err=%v", response, err)
		}
		response.Body.Close()
	}

	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Authorization": {"Bearer test-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var snapshot inspectorSnapshot
	if err := conn.ReadJSON(&snapshot); err != nil {
		t.Fatalf("initial snapshot: %v", err)
	}
}

func TestInspectorStreamPublishesChangesToExistingConnections(t *testing.T) {
	var mu sync.Mutex
	current := inspectorSnapshot{Delta: ServiceUIDelta{Inspector: &inspectorData{}}}
	server := httptest.NewServer(nativeInspectorHandlerWithSnapshot("test-secret", func() inspectorSnapshot { mu.Lock(); defer mu.Unlock(); return current }))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer test-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var initial inspectorSnapshot
	if err := conn.ReadJSON(&initial); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	current = inspectorSnapshot{Delta: ServiceUIDelta{Inspector: &inspectorData{Connections: []inspectorConnection{{ID: "session", AccountID: "account"}}}}}
	mu.Unlock()
	var changed inspectorSnapshot
	if err := conn.ReadJSON(&changed); err != nil {
		t.Fatalf("no update: %v", err)
	}
	if changed.Delta.Inspector == nil || len(changed.Delta.Inspector.Connections) != 1 || changed.Delta.Inspector.Connections[0].ID != "session" {
		t.Fatalf("unexpected update: %+v", changed)
	}
}

func TestInspectorStringsCoverEverySupportedLocale(t *testing.T) {
	for locale := range serviceUIDictionary {
		strings := reflect.ValueOf(serviceUIStringsForLocale(locale).Inspector)
		for i := 0; i < strings.NumField(); i++ {
			if strings.Field(i).String() == "" {
				t.Errorf("%s missing inspector string %s", locale, strings.Type().Field(i).Name)
			}
		}
	}
}

func TestInspectorSourcesRetainAllProvidersWithoutExposingURLs(t *testing.T) {
	hash := strings.Repeat("a", 40)
	magnet := "magnet:?xt=urn:btih:" + hash + "&tr=https%3A%2F%2Fexample.test%2Fsecret-tracker"
	swarmMu.Lock()
	oldMagnets, oldLinks, oldProvenance, oldFormats := playbackMagnets, activeLinks, activeMagnetProvenance, probedFormats
	playbackMagnets = []string{magnet}
	activeLinks = []string{magnet}
	activeMagnetProvenance = map[string]magnetProvenance{hash: {AddonIDs: []string{"addon-a", "addon-b"}}}
	probedFormats = map[string]ffprobeOutput{magnet: {}}
	swarmMu.Unlock()
	t.Cleanup(func() {
		swarmMu.Lock()
		playbackMagnets, activeLinks, activeMagnetProvenance, probedFormats = oldMagnets, oldLinks, oldProvenance, oldFormats
		swarmMu.Unlock()
	})

	snapshot := snapshotInspector()
	sources := snapshot.Delta.Inspector.Resource.Sources
	if len(sources) != 1 || sources[0].InfoHash != hash || !sources[0].Available || !reflect.DeepEqual(sources[0].AddonIDs, []string{"addon-a", "addon-b"}) {
		t.Fatalf("unexpected source provenance: %+v", sources)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-tracker") || strings.Contains(string(encoded), "magnet:?") {
		t.Fatalf("inspector exposed a source URL: %s", encoded)
	}
}

func TestInspectorSourceIdentityIgnoresTrackerChanges(t *testing.T) {
	base := "magnet:?xt=urn:btih:" + strings.Repeat("b", 40)
	if inspectorSourceID(base+"&tr=https%3A%2F%2Fone.test") != inspectorSourceID(base+"&tr=https%3A%2F%2Ftwo.test") {
		t.Fatal("tracker changes altered the source identity")
	}
	if inspectorSourceID(base+"&so=1") == inspectorSourceID(base+"&so=2") {
		t.Fatal("different selected files share an identity")
	}
}

func TestInspectorDisplaysExistingSourceTitlesAndFileWithoutSecrets(t *testing.T) {
	hash := strings.Repeat("d", 40)
	magnet := "magnet:?xt=urn:btih:" + hash
	mediaSourceMu.Lock()
	previousSources := mediaSources
	mediaSources = map[string]mediaSource{"media-test": {Magnet: magnet, FilePath: "folder/episode.mkv"}}
	mediaSourceMu.Unlock()
	swarmMu.Lock()
	oldMagnets, oldLinks, oldProvenance := playbackMagnets, activeLinks, activeMagnetProvenance
	playbackMagnets = nil
	activeLinks = []string{"media-test"}
	activeMagnetProvenance = map[string]magnetProvenance{hash: {Titles: []string{"Release title", "https://example.test/?token=private"}}}
	swarmMu.Unlock()
	t.Cleanup(func() {
		swarmMu.Lock()
		playbackMagnets, activeLinks, activeMagnetProvenance = oldMagnets, oldLinks, oldProvenance
		swarmMu.Unlock()
		mediaSourceMu.Lock()
		mediaSources = previousSources
		mediaSourceMu.Unlock()
	})
	snapshot := snapshotInspector()
	var found *inspectorSource
	for i := range snapshot.Delta.Inspector.Resource.Sources {
		source := &snapshot.Delta.Inspector.Resource.Sources[i]
		if source.InfoHash == hash {
			found = source
			break
		}
	}
	if found == nil || found.FileName != "episode.mkv" || !reflect.DeepEqual(found.Titles, []string{"Release title"}) {
		t.Fatalf("unexpected source metadata: %+v", found)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "token=private") {
		t.Fatal("source metadata exposed a credential")
	}
}

func TestInspectorReportsExistingPlaybackAsSharedResource(t *testing.T) {
	swarmMu.Lock()
	oldState, oldGeneration := currentPlaybackSession, playbackGeneration
	playbackGeneration = 101
	currentPlaybackSession = playbackSessionState{Generation: 101, Revision: 1, Position: 42, Quality: "720p", Audio: "jpn", BufferSeconds: 30}
	swarmMu.Unlock()
	t.Cleanup(func() {
		swarmMu.Lock()
		currentPlaybackSession, playbackGeneration = oldState, oldGeneration
		swarmMu.Unlock()
	})

	snapshot := snapshotInspector()
	playback := snapshot.Delta.Inspector.Resource.Playback
	if playback == nil || playback.Position != 42 || playback.Quality != "720p" || playback.Audio != "jpn" {
		t.Fatalf("unexpected shared playback: %+v", playback)
	}
}

func TestInspectorReportsAudioCandidateSourceWithoutCredentials(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("c", 40) + "&tr=https%3A%2F%2Fexample.test%2Fsecret-tracker"
	swarmMu.Lock()
	previous := selectedAudioCandidates
	selectedAudioCandidates = []AudioCandidate{{Language: "jpn", Source: magnet, StreamIndex: 3, Codec: "aac", Channels: 2}}
	swarmMu.Unlock()
	t.Cleanup(func() { swarmMu.Lock(); selectedAudioCandidates = previous; swarmMu.Unlock() })
	snapshot := snapshotInspector()
	tracks := snapshot.Delta.Inspector.Resource.AudioCandidates
	if len(tracks) != 1 || tracks[0].Language != "jpn" || tracks[0].SourceID != inspectorSourceID(magnet) || tracks[0].Selected {
		t.Fatalf("unexpected inventory: %+v", tracks)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-tracker") {
		t.Fatal("tracker URL leaked")
	}
}
