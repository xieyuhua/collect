package scheduler

import (
	"fmt"
	"os"
	"testing"
	"time"

	"collect/internal/applog"
	"collect/internal/browser"
	"collect/internal/collector"
	"collect/internal/config"
	"collect/internal/model"
	"collect/internal/notify"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Task{}, &model.RunLog{}, &model.StepLog{}, &model.Notification{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// 调度器必须真的按 interval 触发任务，并在 run_logs 里留下 trigger=cron 的记录。
func TestSchedulerFiresIntervalTask(t *testing.T) {
	db := testDB(t)
	cfg := &config.Config{MaxBodyKB: 256, TimeoutSec: 30}
	lg := applog.New(os.DevNull)
	eng := collector.NewEngine(cfg, db, lg, browser.NewManager(cfg, lg), notify.New(db, lg))

	task := model.Task{
		Name: "调度测试", Mode: "api", Enabled: true,
		ScheduleType: "interval", IntervalSec: 5,
		HTTPSteps: "[]",
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}

	s := New(db, eng, lg)
	s.Start()
	defer s.Stop()
	s.Reload(&task)

	// 等一次触发
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		var n int64
		db.Model(&model.RunLog{}).Where("task_id = ? AND trigger = ?", task.ID, "cron").Count(&n)
		if n > 0 {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("12 秒内没有任何 cron 触发的运行记录——定时任务没有执行")
}

// 任务未启用定时方式时不应被调度。
func TestSchedulerIgnoresManualTask(t *testing.T) {
	db := testDB(t)
	cfg := &config.Config{MaxBodyKB: 256, TimeoutSec: 30}
	lg := applog.New(os.DevNull)
	eng := collector.NewEngine(cfg, db, lg, browser.NewManager(cfg, lg), notify.New(db, lg))

	task := model.Task{Name: "手动任务", Mode: "api", Enabled: true, ScheduleType: "manual"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	s := New(db, eng, lg)
	s.Start()
	defer s.Stop()
	s.Reload(&task)

	if next := s.NextRun(task.ID); next != "" {
		t.Fatalf("手动任务不应有下次调度时间，实际 %q", next)
	}
}

// 填了 Cron 表达式但调度方式仍是手动：spec 返回空（不调度）。
// 这正是「配了定时却不执行」的常见误配，接口层应拒绝保存。
func TestSpecRequiresScheduleType(t *testing.T) {
	task := &model.Task{Enabled: true, ScheduleType: "manual", CronExpr: "0 0 8 * * *"}
	if got := spec(task); got != "" {
		t.Fatalf("manual 模式不应产生调度表达式，实际 %q", got)
	}
	task.ScheduleType = "cron"
	if got := spec(task); got != "0 0 8 * * *" {
		t.Fatalf("cron 模式应返回表达式，实际 %q", got)
	}
}
