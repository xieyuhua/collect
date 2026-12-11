package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"collect/internal/config"
	"collect/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var DB *gorm.DB

func Open() (*gorm.DB, error) {
	cfg := config.Get()
	meta := cfg.MetaDB
	typ := strings.ToLower(strings.TrimSpace(meta.Type))
	if typ == "" {
		typ = "sqlite"
	}

	var dialector gorm.Dialector
	switch typ {
	case "mysql":
		dsn, err := metaMySQLDSN(meta)
		if err != nil {
			return nil, err
		}
		dialector = mysql.Open(dsn)
	case "sqlite", "sqlite3":
		dialector = sqlite.Open(filepath.Join(config.DataPath(), "app.db"))
	default:
		return nil, fmt.Errorf("不支持的元数据库类型: %s（仅支持 sqlite / mysql）", meta.Type)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(8)
	sqlDB.SetMaxIdleConns(4)
	sqlDB.SetConnMaxLifetime(time.Hour)
	if typ != "mysql" {
		// SQLite 专属：WAL + busy_timeout，改善并发。
		_ = db.Exec("PRAGMA journal_mode=WAL;").Error
		_ = db.Exec("PRAGMA busy_timeout=8000;").Error
	}
	if err := db.AutoMigrate(
		&model.Task{}, &model.RunLog{}, &model.StepLog{}, &model.DatasetRow{},
		&model.DataSource{}, &model.Notification{}, &model.DedupeKey{}, &model.Setting{},
		&model.Job{}, &model.JobRun{}, &model.JobStepLog{},
	); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	DB = db
	seed(db)
	return db, nil
}

// metaMySQLDSN 由分项配置拼出 go-sql-driver/mysql 的 DSN。
// 若直接填了完整的 dsn 则优先使用。
func metaMySQLDSN(m config.MetaDB) (string, error) {
	if dsn := strings.TrimSpace(m.DSN); dsn != "" {
		return dsn, nil
	}
	if strings.TrimSpace(m.Host) == "" || strings.TrimSpace(m.Database) == "" {
		return "", fmt.Errorf("元数据库为 MySQL 时需要填写 host 与 database")
	}
	port := m.Port
	if port == 0 {
		port = 3306
	}
	params := strings.TrimSpace(m.Params)
	if params == "" {
		params = "charset=utf8mb4&parseTime=True&loc=Local"
	}
	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?%s",
		m.User, m.Password, m.Host, port, m.Database, strings.TrimPrefix(params, "?")), nil
}

func seed(db *gorm.DB) {
	defaults := map[string]string{
		"wecom_enabled":       "false",
		"wecom_webhook":       "",
		"notify_on_failure":   "true",
		"notify_on_success":   "false",
		"max_body_kb":         "256",
		"record_run_request":  "true",
		"record_run_response": "true",
		"record_log_request":  "false",
		"record_log_response": "false",
	}
	for k, v := range defaults {
		var s model.Setting
		if err := db.Where("`key` = ?", k).First(&s).Error; err == gorm.ErrRecordNotFound {
			db.Create(&model.Setting{Key: k, Value: v, UpdatedAt: time.Now()})
		}
	}
}

func GetSetting(key string) string {
	var s model.Setting
	if err := DB.Where("`key` = ?", key).First(&s).Error; err != nil {
		return ""
	}
	return s.Value
}

func SetSetting(key, value string) error {
	s := model.Setting{Key: key, Value: value, UpdatedAt: time.Now()}
	return DB.Save(&s).Error
}
