package library

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lime/internal/store"
)

// 实时监控/手动清理路径：文件删除后删除条目时要写入删除事件队列，
// 且剧集信息必须在季/剧父级被清空前快照下来。
func TestRemoveMissingRecordsDeletionEvents(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "电影", "测试片 Test (2026) {tmdb-1}")
	movie := filepath.Join(movieDir, "测试片.2026.1080p.strm")
	seriesDir := filepath.Join(root, "剧集", "测试剧 (2026) {tmdb-2}")
	episode := filepath.Join(seriesDir, "Season 1", "测试剧.2026.S01E01.strm")
	writeStrm(t, movie, "http://host/strm/123/drive?drive_id=6&file_id=1&size=1000&file_name=a.mp4")
	writeStrm(t, episode, "http://host/strm/123/drive?drive_id=6&file_id=2&size=1000&file_name=b.mp4")

	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertLibrary("测试库", root, "auto"); err != nil {
		t.Fatal(err)
	}
	sc := New(db, slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})))
	if _, err := sc.ScanAll(); err != nil {
		t.Fatal(err)
	}
	if n, err := db.CountPendingDeletions(time.Now().Unix() + 5); err != nil || n != 0 {
		t.Fatalf("pending deletions after initial scan = %d, %v; want 0", n, err)
	}

	if err := os.Remove(movie); err != nil {
		t.Fatal(err)
	}
	if n, err := sc.RemoveMissing([]string{movie}); err != nil || n != 1 {
		t.Fatalf("RemoveMissing movie = %d, %v", n, err)
	}
	if err := os.RemoveAll(seriesDir); err != nil {
		t.Fatal(err)
	}
	if n, err := sc.RemoveMissing([]string{seriesDir}); err != nil || n != 1 {
		t.Fatalf("RemoveMissing series = %d, %v", n, err)
	}

	events, err := db.PendingDeletions(time.Now().Unix()+5, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("deletion events = %d, want 2: %+v", len(events), events)
	}
	movieEv, epEv := events[0], events[1]
	if movieEv.ItemType != store.TypeMovie || !strings.Contains(movieEv.Name, "测试片") ||
		movieEv.LibraryName != "测试库" || movieEv.ProductionYear != 2026 {
		t.Fatalf("movie event = %+v", movieEv)
	}
	if len(movieEv.Paths) != 1 || movieEv.Paths[0] != movie {
		t.Fatalf("movie paths = %v, want [%s]", movieEv.Paths, movie)
	}
	if epEv.ItemType != store.TypeEpisode || epEv.SeriesName != "测试剧" || epEv.SeriesYear != 2026 ||
		epEv.SeasonNumber != 1 || epEv.EpisodeNumber != 1 || epEv.LibraryName != "测试库" {
		t.Fatalf("episode event = %+v", epEv)
	}
	if len(epEv.Paths) != 1 || epEv.Paths[0] != episode {
		t.Fatalf("episode paths = %v, want [%s]", epEv.Paths, episode)
	}
}

// 全量扫描的 stale 清理分支同样要记录删除事件。
func TestStalePruneRecordsDeletionEvents(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "电影", "待清理 (2026) {tmdb-3}")
	movie := filepath.Join(movieDir, "待清理.2026.1080p.strm")
	keepDir := filepath.Join(root, "电影", "保留 (2026) {tmdb-4}")
	keep := filepath.Join(keepDir, "保留.2026.1080p.strm")
	writeStrm(t, movie, "http://host/strm/123/drive?drive_id=6&file_id=1&size=1000&file_name=a.mp4")
	writeStrm(t, keep, "http://host/strm/123/drive?drive_id=6&file_id=2&size=1000&file_name=b.mp4")

	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertLibrary("测试库", root, "movies"); err != nil {
		t.Fatal(err)
	}
	sc := New(db, slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})))
	if _, err := sc.ScanAll(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(movie); err != nil {
		t.Fatal(err)
	}
	// StaleItemsWithSources 用「updated_at < 扫描开始时间」判断，跨过一整秒再扫。
	time.Sleep(1100 * time.Millisecond)
	// 全量扫描会走 pruneStaleItems 分支清理已删除文件的条目。
	if _, err := sc.ScanAll(); err != nil {
		t.Fatal(err)
	}
	events, err := db.PendingDeletions(time.Now().Unix()+5, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("deletion events = %d, want 1: %+v", len(events), events)
	}
	ev := events[0]
	if ev.ItemType != store.TypeMovie || !strings.Contains(ev.Name, "待清理") || ev.LibraryName != "测试库" {
		t.Fatalf("stale deletion event = %+v", ev)
	}
	if len(ev.Paths) != 1 || ev.Paths[0] != movie {
		t.Fatalf("stale paths = %v, want [%s]", ev.Paths, movie)
	}
}
