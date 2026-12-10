package app

import "time"

// workerWakeInterval 是 worker 调度器的唤醒粒度。扫描/同步间隔以秒配置，
// 用一个固定的短 tick 醒来检查「是否到点」，避免把配置值固化进 ticker：
// 管理页把间隔从 5 秒改成 1 秒、或从 300 秒改成 60 秒，都能在下一个 tick
// 按新值重新计算，不需要重启容器。
const workerWakeInterval = time.Second

// workerRunDue 判断是否到了下一轮执行时间。interval 每轮由调用方从当前
// 配置里重新读取，所以修改设置后无需重启进程即可生效。
func workerRunDue(lastRun time.Time, interval time.Duration, now time.Time) bool {
	if lastRun.IsZero() {
		return true
	}
	if interval <= 0 {
		return true
	}
	return !now.Before(lastRun.Add(interval))
}
