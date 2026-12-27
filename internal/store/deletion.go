package store

import (
	"encoding/json"
	"strings"
	"time"
)

// DeletionRecord 是条目被删除前的快照，用于异步发送删除通知。
// 删除完成后条目/片源已不在库里，所以这里必须提前把通知所需字段全部带上。
type DeletionRecord struct {
	LibraryID      string
	LibraryName    string
	ItemID         string
	ItemType       string
	SeriesID       string
	SeriesName     string
	SeriesYear     int
	SeasonNumber   int
	EpisodeNumber  int
	Name           string
	OriginalTitle  string
	ProductionYear int
	Paths          []string
	SourceCount    int
}

// PendingDeletion 是一条尚未通知的删除事件。
type PendingDeletion struct {
	ID             int64
	LibraryID      string
	LibraryName    string
	ItemID         string
	ItemType       string
	SeriesID       string
	SeriesName     string
	SeriesYear     int
	SeasonNumber   int
	EpisodeNumber  int
	Name           string
	OriginalTitle  string
	ProductionYear int
	Paths          []string
	SourceCount    int
	DeletedAt      int64
}

func cleanDeletionPaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// BuildDeletionRecord 在条目删除前构造通知快照：补齐媒体库名、剧集名/年份。
// 必须在真正删除条目/父级之前调用，否则查不到剧集元数据。
func (d *DB) BuildDeletionRecord(it *Item, paths []string) DeletionRecord {
	rec := DeletionRecord{
		ItemID:         it.ID,
		ItemType:       it.Type,
		LibraryID:      it.LibraryID,
		Name:           it.Name,
		OriginalTitle:  it.OriginalTitle,
		ProductionYear: it.ProductionYear,
		Paths:          cleanDeletionPaths(paths),
	}
	if it.LibraryID != "" {
		if lib, err := d.GetLibrary(it.LibraryID); err == nil && lib != nil {
			rec.LibraryName = lib.Name
		}
	}
	switch it.Type {
	case TypeEpisode:
		rec.SeriesID = it.SeriesID
		rec.SeasonNumber = it.ParentIndexNumber
		rec.EpisodeNumber = it.IndexNumber
		if it.SeriesID != "" {
			if series, err := d.GetItem(it.SeriesID); err == nil && series != nil {
				rec.SeriesName = series.Name
				rec.SeriesYear = series.ProductionYear
			}
		}
		// 兜底：剧集元数据已不存在时仍尽量保留可读名称（不会为空）。
		if rec.SeriesName == "" {
			rec.SeriesName = it.Name
			if rec.SeriesYear == 0 {
				rec.SeriesYear = it.ProductionYear
			}
		}
	case TypeSeries:
		rec.SeriesID = it.ID
		rec.SeriesName = it.Name
		rec.SeriesYear = it.ProductionYear
	case TypeSeason:
		rec.SeriesID = it.SeriesID
		if rec.SeriesID == "" {
			rec.SeriesID = it.ParentID
		}
		rec.SeasonNumber = it.IndexNumber
		if rec.SeriesID != "" {
			if series, err := d.GetItem(rec.SeriesID); err == nil && series != nil {
				rec.SeriesName = series.Name
				rec.SeriesYear = series.ProductionYear
			}
		}
		if rec.SeriesName == "" {
			rec.SeriesName = it.Name
			if rec.SeriesYear == 0 {
				rec.SeriesYear = it.ProductionYear
			}
		}
	}
	if rec.SourceCount <= 0 {
		rec.SourceCount = len(rec.Paths)
	}
	return rec
}

// RecordDeletion 把一条删除快照写入待通知队列。
func (d *DB) RecordDeletion(rec DeletionRecord) error {
	if rec.ItemID == "" && rec.Name == "" {
		return nil
	}
	paths := cleanDeletionPaths(rec.Paths)
	if rec.SourceCount <= 0 {
		rec.SourceCount = len(paths)
	}
	rawPaths, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	_, err = d.Exec(`
INSERT INTO deletion_events (
  library_id, library_name, item_id, item_type, series_id, series_name, series_year,
  season_number, episode_number, name, original_title, production_year,
  paths, source_count, deleted_at, notified_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)`,
		rec.LibraryID, rec.LibraryName, rec.ItemID, rec.ItemType,
		rec.SeriesID, rec.SeriesName, rec.SeriesYear,
		rec.SeasonNumber, rec.EpisodeNumber, rec.Name, rec.OriginalTitle, rec.ProductionYear,
		string(rawPaths), rec.SourceCount, time.Now().Unix(),
	)
	return err
}

// RecordItemDeletion 在删除条目之前调用，读取条目/剧集快照并写入删除通知队列。
func (d *DB) RecordItemDeletion(it *Item, paths []string) error {
	if it == nil {
		return nil
	}
	return d.RecordDeletion(d.BuildDeletionRecord(it, paths))
}

// CountPendingDeletions 统计 cutoff 之前删除、还没通知的条目数。
func (d *DB) CountPendingDeletions(cutoff int64) (int, error) {
	var n int
	err := d.QueryRow(`
SELECT COUNT(*) FROM deletion_events
WHERE notified_at = 0 AND deleted_at <= ?`, cutoff).Scan(&n)
	return n, err
}

// PendingDeletions 返回最多 limit 条待通知的删除事件，按删除时间正序，
// 让同一批删除的条目尽量落在同一次聚合里。
func (d *DB) PendingDeletions(cutoff int64, limit int) ([]PendingDeletion, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.Query(`
SELECT id, library_id, library_name, item_id, item_type, series_id, series_name, series_year,
       season_number, episode_number, name, original_title, production_year,
       paths, source_count, deleted_at
FROM deletion_events
WHERE notified_at = 0 AND deleted_at <= ?
ORDER BY deleted_at ASC, id ASC
LIMIT ?`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PendingDeletion, 0, limit)
	for rows.Next() {
		var ev PendingDeletion
		var rawPaths string
		if err := rows.Scan(
			&ev.ID, &ev.LibraryID, &ev.LibraryName, &ev.ItemID, &ev.ItemType,
			&ev.SeriesID, &ev.SeriesName, &ev.SeriesYear,
			&ev.SeasonNumber, &ev.EpisodeNumber, &ev.Name, &ev.OriginalTitle, &ev.ProductionYear,
			&rawPaths, &ev.SourceCount, &ev.DeletedAt,
		); err != nil {
			return nil, err
		}
		if rawPaths != "" {
			_ = json.Unmarshal([]byte(rawPaths), &ev.Paths)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// MarkDeletionsNotified 把一批删除事件标记成已通知（按 500 个一组更新）。
func (d *DB) MarkDeletionsNotified(ids []int64, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	ts := at.Unix()
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		part := ids[start:end]
		args := make([]any, 0, len(part)+1)
		args = append(args, ts)
		for _, id := range part {
			args = append(args, id)
		}
		err := retryBusy(func() error {
			_, err := d.Exec(
				`UPDATE deletion_events SET notified_at = ? WHERE id IN (`+placeholders(len(part))+`)`,
				args...,
			)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// MarkAllPendingDeletionsNotified 在关闭删除通知或批量删除时清空队列。
func (d *DB) MarkAllPendingDeletionsNotified(cutoff int64, at time.Time) (int64, error) {
	res, err := d.Exec(`
UPDATE deletion_events SET notified_at = ?
WHERE notified_at = 0 AND deleted_at <= ?`, at.Unix(), cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
