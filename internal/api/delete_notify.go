package api

import (
	"context"
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"
	"time"

	"lime/internal/notify"
	"lime/internal/store"
)

// deleteTGEnabled 控制删除事件是否通过 Telegram 入库通知 Bot 推送。
// 未设置时默认开启：已经启用入库通知的用户升级后自动收到删除通知，
// 可在面板「Telegram 入库通知」里单独关闭。
func (h *Handler) deleteTGEnabled() bool {
	v, err := h.db.GetSetting("ingest_tg_delete_enabled")
	if err != nil || strings.TrimSpace(v) == "" {
		return true
	}
	return v == "true" || v == "1"
}

func (h *Handler) deletePendingCount() int {
	n, err := h.db.CountPendingDeletions(time.Now().Unix())
	if err != nil {
		return 0
	}
	return n
}

type deleteGroup struct {
	key         string
	isEpisode   bool
	libraryID   string
	libraryName string
	itemID      string
	itemType    string
	seriesID    string
	seriesName  string
	name        string
	year        int
	season      int
	episodeSet  map[int]bool
	episodes    []int
	paths       []string
	pathSeen    map[string]bool
	events      []store.PendingDeletion
}

func (g *deleteGroup) displayName() string {
	if g.isEpisode {
		if g.seriesName != "" {
			return g.seriesName
		}
		if g.name != "" {
			return g.name
		}
	}
	if g.name != "" {
		return g.name
	}
	return g.seriesName
}

func (g *deleteGroup) ids() []int64 {
	out := make([]int64, 0, len(g.events))
	for _, ev := range g.events {
		out = append(out, ev.ID)
	}
	return out
}

func (g *deleteGroup) addPath(p string) {
	p = strings.TrimSpace(p)
	if p == "" || g.pathSeen[p] {
		return
	}
	g.pathSeen[p] = true
	g.paths = append(g.paths, p)
}

// groupDeletions 把待通知的删除事件按「剧 + 季」聚合；电影/其它条目各自成组。
func groupDeletions(events []store.PendingDeletion) []*deleteGroup {
	if len(events) == 0 {
		return nil
	}
	groups := make(map[string]*deleteGroup)
	for _, ev := range events {
		isEpisode := ev.ItemType == store.TypeEpisode
		key := ""
		if isEpisode {
			seriesKey := ev.SeriesID
			if seriesKey == "" {
				if ev.SeriesName != "" {
					seriesKey = "name:" + ev.SeriesName
				} else {
					seriesKey = "item:" + ev.ItemID
				}
			}
			key = "episode|" + seriesKey + "|" + strconv.Itoa(ev.SeasonNumber)
		} else {
			key = ev.ItemType + "|" + ev.ItemID
		}
		g := groups[key]
		if g == nil {
			g = &deleteGroup{
				key:        key,
				isEpisode:  isEpisode,
				libraryID:  ev.LibraryID,
				itemID:     ev.ItemID,
				itemType:   ev.ItemType,
				seriesID:   ev.SeriesID,
				episodeSet: make(map[int]bool, 4),
				pathSeen:   make(map[string]bool, 4),
			}
			groups[key] = g
		}
		if g.libraryName == "" {
			g.libraryName = ev.LibraryName
		}
		if g.seriesName == "" {
			g.seriesName = ev.SeriesName
		}
		if g.name == "" {
			g.name = ev.Name
		}
		if g.year == 0 {
			if ev.SeriesYear > 0 {
				g.year = ev.SeriesYear
			} else {
				g.year = ev.ProductionYear
			}
		}
		if isEpisode {
			if ev.EpisodeNumber > 0 {
				g.episodeSet[ev.EpisodeNumber] = true
			}
			if g.season == 0 {
				g.season = ev.SeasonNumber
			}
		}
		for _, p := range ev.Paths {
			g.addPath(p)
		}
		g.events = append(g.events, ev)
	}

	out := make([]*deleteGroup, 0, len(groups))
	for _, g := range groups {
		g.episodes = make([]int, 0, len(g.episodeSet))
		for n := range g.episodeSet {
			g.episodes = append(g.episodes, n)
		}
		sort.Ints(g.episodes)
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		ni, nj := out[i].displayName(), out[j].displayName()
		if ni != nj {
			return ni < nj
		}
		if out[i].season != out[j].season {
			return out[i].season < out[j].season
		}
		return out[i].key < out[j].key
	})
	return out
}

func (g *deleteGroup) fileCount() int {
	if len(g.paths) > 0 {
		return len(g.paths)
	}
	return len(g.events)
}

func (h *Handler) formatDeleteMessage(g *deleteGroup) string {
	var b strings.Builder
	b.WriteString("🗑️ <b>删除通知：")
	b.WriteString(html.EscapeString(g.displayName()))
	if g.year > 0 {
		fmt.Fprintf(&b, " (%d)", g.year)
	}
	if g.isEpisode {
		b.WriteString(" ")
		b.WriteString(episodeRangeLabel(g.season, g.episodes))
	}
	b.WriteString("</b>\n")

	if g.libraryName != "" {
		b.WriteString("📚 媒体库：")
		b.WriteString(html.EscapeString(g.libraryName))
		b.WriteString("\n")
	}
	b.WriteString("🧾 文件：")
	b.WriteString(strconv.Itoa(g.fileCount()))
	b.WriteString("个\n")
	if len(g.paths) > 0 {
		first := g.paths[0]
		if len(g.paths) > 1 {
			first = fmt.Sprintf("%s 等 %d 个", first, len(g.paths))
		}
		b.WriteString("📁 路径：")
		b.WriteString(html.EscapeString(first))
		b.WriteString("\n")
	}
	b.WriteString("⏱️ 时间：")
	b.WriteString(time.Now().Format("2006-01-02 15:04:05"))
	return b.String()
}

// deletionWebhookPayload 生成 Emby/Jellyfin 风格的删除事件 payload。
// Event=library.deleted，NotificationType=ItemDeleted；另带顶层 Paths/Path 方便下游按文件处理。
func (h *Handler) deletionWebhookPayload(g *deleteGroup) map[string]any {
	paths := make([]string, len(g.paths))
	copy(paths, g.paths)
	episodes := make([]int, len(g.episodes))
	copy(episodes, g.episodes)

	p := h.webhookBase("delete", "Media Removed")
	p["Library"] = map[string]any{"Name": g.libraryName}
	p["IsEpisode"] = g.isEpisode
	p["Season"] = g.season
	p["Episodes"] = episodes
	sources := len(paths)
	if sources == 0 {
		sources = len(g.events)
	}
	p["Sources"] = sources
	p["Paths"] = paths
	if len(paths) > 0 {
		p["Path"] = paths[0]
	}

	item := map[string]any{
		"Name":           g.displayName(),
		"Id":             g.itemID,
		"Type":           g.itemType,
		"ProductionYear": g.year,
		"SeriesId":       g.seriesID,
		"LibraryId":      g.libraryID,
		"MediaType":      "Video",
	}
	if g.isEpisode {
		// 和入库事件一致：剧集分组时 Item 是所属剧集（Series），单集号在 Episodes 里。
		if g.seriesID != "" {
			item["Id"] = g.seriesID
		}
		item["Type"] = store.TypeSeries
		item["Name"] = g.displayName()
	}
	if len(paths) > 0 {
		item["Path"] = paths[0]
	}
	p["Item"] = item
	return p
}

// processDeleteNotifications 是删除通知 worker：
// 把 deletion_events 里未通知的事件按剧/季聚合，经 Telegram（可选）和 Webhook delete 事件发出，
// 发送成功后才标记 notified_at；Webhook 失败留到下一轮重试。
func (h *Handler) processDeleteNotifications() {
	if h.db == nil {
		return
	}
	// 全量/增量扫描进行中先不处理，等扫描结束聚合处理，避免边删边刷消息。
	if h.scanner != nil && h.scanner.Status().Running {
		return
	}
	cfg := h.ingestNotifySettings()
	now := time.Now()
	tgOn := cfg.Enabled && h.deleteTGEnabled() && h.ingestNotifier != nil && h.ingestNotifier.Configured()
	hookOn := h.webhook != nil && h.webhook.EventEnabled("delete")
	if !tgOn && !hookOn {
		if n, err := h.db.MarkAllPendingDeletionsNotified(now.Unix(), now); err == nil && n > 0 {
			h.log.Debug("deletion notify disabled, drained", "events", n)
		}
		return
	}

	cutoff := now.Unix()
	count, err := h.db.CountPendingDeletions(cutoff)
	if err != nil {
		h.log.Warn("deletion notify count", "err", err)
		return
	}
	if count == 0 {
		return
	}

	// 大量删除（一次清目录/删库等）避免逐条刷屏：只开 Telegram 或数量超过硬上限时发汇总，
	// 配了 Webhook 且数量适中时按组逐条发（每轮最多处理 BulkLimit 条事件，剩余下一轮继续）。
	if count > cfg.BulkLimit {
		if !hookOn || count > ingestWebhookBulkHardLimit {
			if hookOn && count > ingestWebhookBulkHardLimit {
				h.log.Warn("deletion bulk too large for webhook, skip per-event events", "pending", count)
			}
			if tgOn {
				text := fmt.Sprintf("🗑️ <b>删除通知</b>\n本次批量删除 %d 个文件，已跳过逐条通知。", count)
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				err := h.ingestNotifier.SendMessageNow(ctx, "delete", notify.Message{Text: text})
				cancel()
				if err != nil {
					h.log.Warn("deletion bulk summary failed", "events", count, "err", err)
					return
				}
			}
			if _, err := h.db.MarkAllPendingDeletionsNotified(cutoff, now); err != nil {
				h.log.Warn("mark bulk deletions notified", "err", err)
			}
			return
		}
	}

	pending, err := h.db.PendingDeletions(cutoff, cfg.BulkLimit+1)
	if err != nil {
		h.log.Warn("load pending deletions", "err", err)
		return
	}
	groups := groupDeletions(pending)
	for _, g := range groups {
		key := "delete|" + g.key
		if !h.ingestRetryAllowed(key, now) {
			continue
		}
		ok := true
		if tgOn {
			ok = false
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := h.ingestNotifier.SendMessageNow(ctx, "delete", notify.Message{Text: h.formatDeleteMessage(g)})
			cancel()
			if err != nil {
				attempt, delay := h.recordIngestFailure(key, time.Now())
				h.log.Warn("deletion telegram notify failed", "item", g.displayName(), "events", len(g.events),
					"attempt", attempt, "retry_in", delay.String(), "err", err)
			} else {
				ok = true
			}
		}
		if hookOn {
			ctx, cancel := context.WithTimeout(context.Background(), 32*time.Second)
			err := h.webhook.NotifySync(ctx, "delete", h.deletionWebhookPayload(g))
			cancel()
			if err != nil {
				attempt, delay := h.recordIngestFailure(key, time.Now())
				h.log.Warn("deletion webhook failed, will retry next cycle",
					"item", g.displayName(), "events", len(g.events),
					"attempt", attempt, "retry_in", delay.String(), "err", err)
				// 接收方不可用时停止本轮，避免把后面几百组全部打一遍再失败。
				break
			}
		}
		if !ok {
			continue
		}
		if err := h.db.MarkDeletionsNotified(g.ids(), now); err != nil {
			h.log.Warn("mark deletions notified", "item", g.displayName(), "err", err)
			continue
		}
		h.clearIngestRetry(key)
		h.log.Info("deletions notified", "item", g.displayName(), "events", len(g.events), "paths", len(g.paths))
		if tgOn {
			time.Sleep(400 * time.Millisecond)
		}
	}
}
