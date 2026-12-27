package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"lime/internal/store"
)

func TestDeleteNotificationsWebhookAndTelegram(t *testing.T) {
	env := newTestEnv(t)
	lib, err := env.db.UpsertLibrary("综艺", "/strm/综艺", "tvshows")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.UpsertItem(&store.Item{
		ID: "s1", LibraryID: lib.ID, ParentID: lib.ID, Type: store.TypeSeries,
		Name: "测试剧", SortName: "测试剧", ProductionYear: 2025, TmdbID: "123",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.UpsertItem(&store.Item{
		ID: "se1", LibraryID: lib.ID, ParentID: "s1", Type: store.TypeSeason,
		Name: "第 2 季", SortName: "Season 02", SeriesID: "s1", IndexNumber: 2,
	}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2, 3} {
		id := fmt.Sprintf("e%d", n)
		if err := env.db.UpsertItem(&store.Item{
			ID: id, LibraryID: lib.ID, ParentID: "se1", Type: store.TypeEpisode,
			Name:     fmt.Sprintf("第 %d 集", n),
			SeriesID: "s1", SeasonID: "se1", ParentIndexNumber: 2, IndexNumber: n,
		}); err != nil {
			t.Fatal(err)
		}
		it, err := env.db.GetItem(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.db.RecordItemDeletion(it, []string{fmt.Sprintf("/strm/综艺/测试剧/S02E0%d.strm", n)}); err != nil {
			t.Fatal(err)
		}
	}

	var tgMu sync.Mutex
	var tgTexts []string
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(body, &p)
		tgMu.Lock()
		if s, ok := p["text"].(string); ok {
			tgTexts = append(tgTexts, s)
		}
		tgMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer tgSrv.Close()

	var hookMu sync.Mutex
	var hookEvents []string
	var hookPayloads []map[string]any
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(body, &p)
		hookMu.Lock()
		hookEvents = append(hookEvents, r.Header.Get("X-LiMe-Event"))
		hookPayloads = append(hookPayloads, p)
		hookMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	for k, v := range map[string]string{
		"ingest_tg_enabled":   "true",
		"ingest_tg_mode":      "custom",
		"ingest_tg_bot_token": "123:test",
		"ingest_tg_chat_id":   "-1001",
		"webhook_enabled":     "true",
		"webhook_url":         hookSrv.URL,
		"webhook_events":      "delete",
	} {
		if err := env.db.SetSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}
	env.api.ingestNotifier.SetAPIBaseForTest(tgSrv.URL)
	env.api.ingestNotifier.SetConfig(env.api.ingestTGConfig())
	env.api.webhook.SetConfig(env.api.webhookConfig())

	env.api.processDeleteNotifications()

	// Telegram：三集合并成一条，删除通知文本与入库风格一致。
	tgMu.Lock()
	if len(tgTexts) != 1 {
		t.Fatalf("telegram messages = %d, want 1: %v", len(tgTexts), tgTexts)
	}
	tgText := tgTexts[0]
	tgMu.Unlock()
	for _, want := range []string{
		"删除通知：测试剧 (2025) S02 E01-E03",
		"媒体库：综艺",
		"文件：3个",
		"路径：/strm/综艺/测试剧/S02E01.strm 等 3 个",
	} {
		if !strings.Contains(tgText, want) {
			t.Fatalf("telegram text missing %q: %q", want, tgText)
		}
	}

	// Webhook：一个聚合事件，事件名/类型兼容 Emby/Jellyfin。
	hookMu.Lock()
	if len(hookEvents) != 1 || hookEvents[0] != "delete" {
		t.Fatalf("webhook events = %v, want [delete]", hookEvents)
	}
	p := hookPayloads[0]
	hookMu.Unlock()
	if p["Event"] != "library.deleted" || p["NotificationType"] != "ItemDeleted" {
		t.Fatalf("webhook event/type = %v / %v", p["Event"], p["NotificationType"])
	}
	if p["Title"] != "Media Removed" || p["IsEpisode"] != true || p["Season"] != float64(2) || p["Sources"] != float64(3) {
		t.Fatalf("webhook payload = %+v", p)
	}
	eps, ok := p["Episodes"].([]any)
	if !ok || len(eps) != 3 || eps[0] != float64(1) || eps[2] != float64(3) {
		t.Fatalf("episodes = %#v", p["Episodes"])
	}
	paths, ok := p["Paths"].([]any)
	if !ok || len(paths) != 3 || paths[0] != "/strm/综艺/测试剧/S02E01.strm" {
		t.Fatalf("paths = %#v", p["Paths"])
	}
	item, _ := p["Item"].(map[string]any)
	if item["Name"] != "测试剧" || item["Type"] != "Series" || item["Id"] != "s1" || item["ProductionYear"] != float64(2025) {
		t.Fatalf("item = %#v", item)
	}
	if libObj, _ := p["Library"].(map[string]any); libObj["Name"] != "综艺" {
		t.Fatalf("library = %#v", p["Library"])
	}

	// 发送成功后标记已通知，不会重复发送。
	if n, err := env.db.CountPendingDeletions(time.Now().Unix() + 5); err != nil || n != 0 {
		t.Fatalf("pending deletions after send = %d, %v; want 0", n, err)
	}
	env.api.processDeleteNotifications()
	hookMu.Lock()
	hookN := len(hookEvents)
	hookMu.Unlock()
	tgMu.Lock()
	tgN := len(tgTexts)
	tgMu.Unlock()
	if hookN != 1 || tgN != 1 {
		t.Fatalf("sent again after notified: webhook=%d telegram=%d", hookN, tgN)
	}
}

// 电影删除：单独事件；关闭 Telegram 删除推送时只走 Webhook。
func TestDeleteNotificationMovieAndTelegramSwitch(t *testing.T) {
	env := newTestEnv(t)
	lib, err := env.db.UpsertLibrary("电影", "/strm/电影", "movies")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.UpsertItem(&store.Item{
		ID: "m1", LibraryID: lib.ID, ParentID: lib.ID, Type: store.TypeMovie,
		Name: "测试电影", SortName: "测试电影", ProductionYear: 2024, TmdbID: "9",
	}); err != nil {
		t.Fatal(err)
	}
	it, err := env.db.GetItem("m1")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.RecordItemDeletion(it, []string{"/strm/电影/测试电影 (2024)/测试电影.strm"}); err != nil {
		t.Fatal(err)
	}

	var tgHits int
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tgHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer tgSrv.Close()

	var hookMu sync.Mutex
	var hookPayload map[string]any
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(body, &p)
		hookMu.Lock()
		hookPayload = p
		hookMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	for k, v := range map[string]string{
		"ingest_tg_enabled":        "true",
		"ingest_tg_mode":           "custom",
		"ingest_tg_bot_token":      "123:test",
		"ingest_tg_chat_id":        "-1001",
		"ingest_tg_delete_enabled": "false",
		"webhook_enabled":          "true",
		"webhook_url":              hookSrv.URL,
		"webhook_events":           "delete",
	} {
		if err := env.db.SetSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}
	env.api.ingestNotifier.SetAPIBaseForTest(tgSrv.URL)
	env.api.ingestNotifier.SetConfig(env.api.ingestTGConfig())
	env.api.webhook.SetConfig(env.api.webhookConfig())

	env.api.processDeleteNotifications()
	if tgHits != 0 {
		t.Fatalf("telegram should be disabled for deletions, hits = %d", tgHits)
	}
	hookMu.Lock()
	p := hookPayload
	hookMu.Unlock()
	if p["Event"] != "library.deleted" || p["NotificationType"] != "ItemDeleted" || p["IsEpisode"] != false {
		t.Fatalf("movie payload = %+v", p)
	}
	if item, _ := p["Item"].(map[string]any); item["Name"] != "测试电影" || item["Type"] != "Movie" || item["Id"] != "m1" {
		t.Fatalf("movie item = %#v", p["Item"])
	}
	if p["Path"] != "/strm/电影/测试电影 (2024)/测试电影.strm" {
		t.Fatalf("movie path = %#v", p["Path"])
	}
	eps, ok := p["Episodes"].([]any)
	if !ok || len(eps) != 0 {
		t.Fatalf("movie episodes = %#v, want empty array", p["Episodes"])
	}
	if n, err := env.db.CountPendingDeletions(time.Now().Unix() + 5); err != nil || n != 0 {
		t.Fatalf("pending after movie send = %d, %v; want 0", n, err)
	}
}
