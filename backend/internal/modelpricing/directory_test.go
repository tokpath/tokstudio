package modelpricing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"gorm.io/gorm"
)

const directoryFixture = `{
	"openai": {"name": "OpenAI", "models": {
		"gpt-directory": {
			"id": "gpt-directory", "name": "GPT Directory",
			"canonical_model_id": "openai/gpt-directory", "last_updated": "2026-11-20",
			"modalities": {"input": ["image", "text"], "output": ["text"]},
			"limit": {"context": 400000, "input": 300000, "output": 100000},
			"cost": {"input": 2.50, "output": 15, "cache_read": 0, "input_audio": 3, "output_audio": 4, "reasoning": 1e-7,
				"context_over_200k": {"input": 5, "output": 22.5},
				"tiers": [{"input": 5, "output": 22.5, "tier": {"type": "context", "size": 272000}}]}
		},
		"gpt-alias": {"id": "gpt-alias", "name": "GPT Alias", "aliases": ["gpt-directory", "ambiguous"], "cost": {"input": 9}},
		"gpt-other": {"id": "gpt-other", "name": "GPT Other", "aliases": ["ambiguous"]}
	}},
	"google": {"name": "Google", "models": {
		"gemini-directory": {"name": "Gemini Directory", "modalities": {"input": ["pdf", "text"], "output": ["text"]},
			"limit": {"context": 1048576, "output": 65536}, "cost": {"input": 2, "context_over_200k": {"input": 4}}},
		"relay": {"name": "Relay", "canonical_model_id": "openai/gpt-directory", "cost": {"input": 7}}
	}},
	"alibaba": {"name": "Alibaba", "models": {"qwen-fixture": {"name": "Qwen Fixture", "canonical_model_id":"alibaba/qwen-fixture","cost":{"input":1}}}},
	"alibaba-cn": {"name": "Alibaba China", "models": {"qwen-fixture": {"name": "Qwen Fixture", "canonical_model_id":"alibaba/qwen-fixture","cost":{"input":2}}}},
	"deepseek": {"name": "DeepSeek", "models": {"deepseek-fixture": {"name": "DeepSeek Fixture", "canonical_model_id":"deepseek/deepseek-release","aliases":["deepseek-approved-name"],"cost":{"input":1}}}},
	"xai": {"name":"xAI", "models": {"grok-fixture": {"name":"Grok Fixture", "cost":{"input":0.2,"output":1.5}}}},
	"openrouter": {"name": "OpenRouter", "models": {
		"openai/gpt-directory.proxy": {"canonical_model_id": "openai/gpt-directory", "cost": {"input": 9, "output": 999}},
		"openai/gpt-other": {"name": "Looks Like GPT Other", "cost": {"input": 100}}
	}}
}`

func TestDirectoryNormalizationUsesFirstPartyRatesAndExplicitTierThreshold(t *testing.T) {
	models, proxies, err := parseDirectory([]byte(directoryFixture))
	if err != nil || len(models) != 8 || len(proxies) != 2 {
		t.Fatalf("models=%v proxies=%v err=%v", models, proxies, err)
	}
	var google, gpt DirectoryModel
	for _, model := range models {
		switch model.ID {
		case "gemini-directory":
			google = model
		case "gpt-directory":
			gpt = model
		}
	}
	if google.Provider != "google" || google.Limits.Input != 0 || google.Limits.Context != 1048576 ||
		strings.Join(google.InputModalities, ",") != "pdf,text" ||
		len(google.Pricing.Tiers) != 1 || google.Pricing.Tiers[0].AboveInputTokens != 200000 {
		t.Fatal(google)
	}
	if gpt.ID != "gpt-directory" || gpt.Source != "models.dev" || gpt.SourceURL != ModelsDevSourceURL || gpt.LastUpdated != "2026-11-20" ||
		gpt.Pricing.Currency != "USD" || gpt.Pricing.Base["input"].String() != "2.5" ||
		gpt.Pricing.Base["reasoning"].String() != "0.0000001" || gpt.Pricing.Base["output_audio"].String() != "4" {
		t.Fatal(gpt)
	}
	if value, present := gpt.Pricing.Base["cache_read"]; !present || !value.IsZero() {
		t.Fatal("explicit zero missing")
	}
	if _, present := gpt.Pricing.Base["cache_write"]; present {
		t.Fatal("missing rate became a price")
	}
	if len(gpt.Pricing.Tiers) != 1 || gpt.Pricing.Tiers[0].AboveInputTokens != 272000 || gpt.Pricing.Tiers[0].Rates["output"].String() != "22.5" {
		t.Fatal(gpt.Pricing.Tiers)
	}
	for _, proxy := range proxies {
		if proxy.ReferenceProvider != "openai" || proxy.ReferenceModel != "gpt-directory" {
			t.Fatal(proxy)
		}
	}
	invalid := strings.Replace(directoryFixture, `"input": 2.50`, `"input": -2.50`, 1)
	if _, _, err = parseDirectory([]byte(invalid)); err == nil {
		t.Fatal("accepted negative model price")
	}
}

func TestDirectoryProviderForURLRequiresExactAPIHost(t *testing.T) {
	for endpoint, want := range map[string]string{
		"https://api.x.ai/v1":                                   "xai",
		"https://api.moonshot.ai/v1":                            "moonshotai",
		"https://dashscope.aliyuncs.com/compatible-mode/v1":     "alibaba-cn",
		"https://generativelanguage.googleapis.com/v1beta":      "google",
		"https://eu.openrouter.ai:443/api/v1":                   "openrouter",
		"https://api.openai.com.proxy.example.test/v1":          "",
		"https://api.openai.com:8443/v1":                        "",
		"http://api.openai.com/v1":                              "",
		"https://api.openai.com@proxy.example.test/v1":          "",
		"https://proxy.example.test/v1/provider/api.openai.com": "",
	} {
		if got := DirectoryProviderForURL(endpoint); got != want {
			t.Errorf("%s matched %q, want %q", endpoint, got, want)
		}
	}
}

func TestPostgresDirectorySyncKeepsAcceptedRowsAndSearchesLocally(t *testing.T) {
	db := dbtest.New(t)
	migration, err := migrations.ReadFile("migrate/0007_model_directory.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec(string(migration)).Error; err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	var reject atomic.Bool
	var payload atomic.Value
	payload.Store(directoryFixture)
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if reject.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, payload.Load().(string))
	}))
	t.Cleanup(feed.Close)
	ctx := t.Context()
	s := Service{DB: db, AllowTestLoopback: true, TestDirectorySourceURL: feed.URL}
	if err = s.RunDirectorySync(ctx); err != nil {
		t.Fatal(err)
	}
	getVersion := func(provider, id string) string {
		t.Helper()
		var version string
		err := db.Raw("SELECT xmin::text FROM model_directory_rows WHERE provider=? AND model_id=?", provider, id).Row().Scan(&version)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	before, err := s.DirectorySettings(ctx)
	if err != nil || before.Version == "" || before.SnapshotAt == nil || before.LastSuccessAt == nil || before.SyncRequested {
		t.Fatal(before, err)
	}
	openAIBefore, googleBefore := getVersion("openai", "gpt-directory"), getVersion("google", "gemini-directory")
	for _, key := range [][2]string{{"openai", "gpt-directory"}, {"openrouter", "openai/gpt-directory.proxy"}} {
		model, err := s.DirectoryModel(ctx, key[0], key[1])
		if err != nil || model.Provider != "openai" || model.Pricing.Base["output"].String() != "15" ||
			model.Version != before.Version || !model.SyncedAt.Equal(*before.SnapshotAt) {
			t.Fatal(key, model, err)
		}
	}
	gemini, err := s.DirectoryModel(ctx, "gemini", "models/gemini-directory")
	if err != nil || gemini.Provider != "google" {
		t.Fatal(gemini, err)
	}
	if _, err = s.DirectoryModel(ctx, "openai", "ambiguous"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("ambiguous first-party alias resolved", err)
	}
	if _, err = s.DirectoryModel(ctx, "openrouter", "openai/gpt-other"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("unverified proxy alias resolved", err)
	}
	const customURL = "https://proxy.example.test/v1"
	for _, test := range []struct {
		name, endpoint string
		ids            []string
		provider, id   string
		err            error
	}{
		{"unique upstream ID beats aliases", customURL, []string{"gpt-directory"}, "openai", "gpt-directory", nil},
		{"unique canonical ID", customURL, []string{"deepseek/deepseek-release"}, "deepseek", "deepseek-fixture", nil},
		{"unique native alias", customURL, []string{"deepseek-approved-name"}, "deepseek", "deepseek-fixture", nil},
		{"matching raw and normalized IDs count once", customURL, []string{"models/gemini-directory", "gemini-directory"}, "google", "gemini-directory", nil},
		{"confirmed qualified proxy alias", customURL, []string{"openai/gpt-directory.proxy"}, "openai", "gpt-directory", nil},
		{"EU OpenRouter canonical", "https://eu.openrouter.ai/api/v1", []string{"openai/gpt-directory.proxy"}, "openai", "gpt-directory", nil},
		{"EU OpenRouter unverified alias", "https://eu.openrouter.ai/api/v1", []string{"openai/gpt-other"}, "", "", gorm.ErrRecordNotFound},
		{"native DeepSeek", "https://api.deepseek.com/v1", []string{"deepseek-fixture"}, "deepseek", "deepseek-fixture", nil},
		{"native scope does not guess another lab", "https://api.deepseek.com/v1", []string{"gpt-directory"}, "", "", gorm.ErrRecordNotFound},
		{"native Alibaba China", "https://dashscope.aliyuncs.com/compatible-mode/v1", []string{"qwen-fixture"}, "alibaba-cn", "qwen-fixture", nil},
		{"native Alibaba international", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", []string{"qwen-fixture"}, "alibaba", "qwen-fixture", nil},
		{"ambiguous regional rates", customURL, []string{"qwen-fixture"}, "", "", ErrDirectoryMatchAmbiguous},
		{"ambiguous aliases", customURL, []string{"ambiguous"}, "", "", ErrDirectoryMatchAmbiguous},
		{"conflicting exact identifiers", customURL, []string{"gpt-directory", "grok-fixture"}, "", "", ErrDirectoryMatchAmbiguous},
		{"substring is a search query, not a model identifier", customURL, []string{"deepseek-fix"}, "", "", gorm.ErrRecordNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref, err := s.MatchDirectoryModel(ctx, test.endpoint, test.ids...)
			if !errors.Is(err, test.err) || ref.Provider != test.provider || ref.ID != test.id {
				t.Fatalf("matched %s/%s with %v", ref.Provider, ref.ID, err)
			}
		})
	}
	choices, err := s.SearchDirectory(ctx, "directory.proxy", "")
	if err != nil || len(choices) != 1 || choices[0].ID != "gpt-directory" {
		t.Fatal(choices, err)
	}
	if err = s.RunDirectorySync(ctx); err != nil || requests.Load() != 1 {
		t.Fatal("directory lookup or idle worker refetched the feed", requests.Load(), err)
	}
	if err = s.RequestDirectorySync(ctx); err != nil {
		t.Fatal(err)
	}
	payload.Store(strings.Replace(directoryFixture, `"input": 2.50`, `"input": 2.5`, 1) + "\n")
	if err = s.RunDirectorySync(ctx); err != nil || requests.Load() != 2 {
		t.Fatal("manual refresh did not fetch", requests.Load(), err)
	}
	after, err := s.DirectorySettings(ctx)
	if err != nil || before.Version != after.Version || !before.SnapshotAt.Equal(*after.SnapshotAt) ||
		!after.LastSuccessAt.After(*before.LastSuccessAt) || getVersion("openai", "gpt-directory") != openAIBefore {
		t.Fatal("unchanged directory was rewritten", before, after, err)
	}
	reject.Store(true)
	if err = s.RequestDirectorySync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.RunDirectorySync(ctx); err == nil {
		t.Fatal("feed failure was unreported")
	}
	broken, err := s.DirectorySettings(ctx)
	if err != nil || broken.LastError == "" || broken.SyncRequested || after.Version != broken.Version || !after.LastSuccessAt.Equal(*broken.LastSuccessAt) {
		t.Fatal("failed refresh changed accepted snapshot", after, broken, err)
	}
	if err = s.RunDirectorySync(ctx); err != nil || requests.Load() != 3 {
		t.Fatal("failed refresh retried without backoff", requests.Load(), err)
	}
	if err = db.Exec("UPDATE model_directory_settings SET last_attempt_at=now()-interval '6 minutes'").Error; err != nil {
		t.Fatal(err)
	}
	reject.Store(false)
	payload.Store(strings.Replace(directoryFixture, `"input": 2.50`, `"input": 3.50`, 1))
	if err = s.RunDirectorySync(ctx); err != nil || requests.Load() != 4 {
		t.Fatal("directory retry was not fetched", requests.Load(), err)
	}
	updated, err := s.DirectoryModel(ctx, "openai", "gpt-directory")
	if err != nil || updated.Version == after.Version || updated.Pricing.Base["input"].String() != "3.5" ||
		getVersion("openai", "gpt-directory") == openAIBefore || getVersion("google", "gemini-directory") != googleBefore {
		t.Fatal("changed refresh did not selectively update rows", updated, err)
	}
	if err = db.Exec("UPDATE model_directory_settings SET last_success_at=now()-interval '25 hours',last_attempt_at=now()-interval '25 hours'").Error; err != nil {
		t.Fatal(err)
	}
	payload.Store(`{"xai":{"models":{"grok-fixture":{"name":"Grok Fixture","cost":{"input":0.2,"output":1.5}}}}}`)
	if err = s.RunDirectorySync(ctx); err != nil || requests.Load() != 5 {
		t.Fatal("daily sync did not fetch", requests.Load(), err)
	}
	if _, err = s.DirectoryModel(ctx, "openrouter", "openai/gpt-directory.proxy"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("removed first-party model is still available through a proxy alias", err)
	}
}

func TestPostgresDirectorySyncKeepsRequestsQueuedDuringFetch(t *testing.T) {
	db := dbtest.New(t)
	migration, err := migrations.ReadFile("migrate/0007_model_directory.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec(string(migration)).Error; err != nil {
		t.Fatal(err)
	}
	firstFetch := make(chan struct{})
	releaseFirstFetch := make(chan struct{})
	var requests atomic.Int64
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(firstFetch)
			select {
			case <-r.Context().Done():
				return
			case <-releaseFirstFetch:
			}
		}
		fmt.Fprint(w, directoryFixture)
	}))
	t.Cleanup(feed.Close)
	s := Service{DB: db, AllowTestLoopback: true, TestDirectorySourceURL: feed.URL}
	ctx := t.Context()
	finished := make(chan error, 1)
	go func() { finished <- s.RunDirectorySync(ctx) }()
	select {
	case <-time.After(10 * time.Second):
		t.Fatal("initial sync never started")
	case <-firstFetch:
	}
	requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err = s.RequestDirectorySync(requestCtx)
	close(releaseFirstFetch)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-finished; err != nil {
		t.Fatal(err)
	}
	state, err := s.DirectorySettings(ctx)
	if err != nil || !state.SyncRequested {
		t.Fatal("request during fetch was lost", state, err)
	}
	if err = s.RunDirectorySync(ctx); err != nil || requests.Load() != 2 {
		t.Fatal("pending refresh was not processed", requests.Load(), err)
	}
}
