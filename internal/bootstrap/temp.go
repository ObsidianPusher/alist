package bootstrap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alist-org/alist/v3/internal/conf"
	"github.com/alist-org/alist/v3/internal/db"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/setting"
	"github.com/alist-org/alist/v3/pkg/utils"
	log "github.com/sirupsen/logrus"
)

const (
	defaultTempFileCleanupRetentionHours = 24
	tempCleanupScanInterval              = 5 * time.Minute
)

var aListTempFilePrefixes = []string{
	// Keep legacy prefixes so upgrading instances still purge old temp files.
	"file-",
	"thumb-video-",
	"thumb-video-seg-",
}

func isAListTempFile(name string) bool {
	for _, prefix := range aListTempFilePrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func getTempFileCleanupRetention() time.Duration {
	retentionHours := setting.GetInt(conf.TempFileCleanupRetentionHours, defaultTempFileCleanupRetentionHours)
	if retentionHours <= 0 {
		retentionHours = defaultTempFileCleanupRetentionHours
	}
	return time.Duration(retentionHours) * time.Hour
}

func cleanupAListTempFiles(dir string, retention time.Duration, force bool, protected map[string]bool) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Errorf("failed list temp files in %s: %v", dir, err)
		return
	}
	now := time.Now()
	for _, entry := range entries {
		name := entry.Name()
		if !isAListTempFile(name) {
			continue
		}
		candidate, err := filepath.Abs(filepath.Join(dir, name))
		if err != nil || protected[candidate] {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			log.Warnf("failed stat temp file %s: %v", filepath.Join(dir, name), err)
			continue
		}
		if !force {
			if retention <= 0 {
				continue
			}
			if now.Sub(info.ModTime()) < retention {
				continue
			}
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			log.Warnf("failed delete temp file %s: %v", filepath.Join(dir, name), err)
		}
	}
}

// Persisted upload payloads must survive cleanup until task recovery opens them.
// Fail closed if snapshots cannot be read: deleting an unknown payload is irreversible.
func cleanupTempFilesPreservingUploads(dir string, retention time.Duration, force bool) {
	database := db.GetDb()
	if database == nil {
		return
	}
	var snapshots []model.TaskItem
	if err := database.Where(map[string]any{"key": []string{"upload", "baidu_upload"}}).Find(&snapshots).Error; err != nil {
		log.Warnf("skip temp cleanup: failed read upload snapshots: %v", err)
		return
	}
	protected := make(map[string]bool)
	for _, snapshot := range snapshots {
		var uploads []struct {
			TempFilePath string `json:"temp_file_path"`
		}
		if err := json.Unmarshal([]byte(snapshot.PersistData), &uploads); err != nil {
			log.Warnf("skip temp cleanup: invalid %s snapshot: %v", snapshot.Key, err)
			return
		}
		for _, upload := range uploads {
			if upload.TempFilePath == "" {
				continue
			}
			file, err := filepath.Abs(upload.TempFilePath)
			if err != nil {
				log.Warnf("skip temp cleanup: invalid upload path: %v", err)
				return
			}
			for parent := file; ; parent = filepath.Dir(parent) {
				protected[parent] = true
				if filepath.Dir(parent) == parent {
					break
				}
			}
		}
	}
	cleanupAListTempFiles(dir, retention, force, protected)
}

func CleanTempDir() {
	if conf.Conf == nil {
		return
	}
	cleanupTempFilesPreservingUploads(conf.Conf.TempDir, 0, true)
}

func InitTempCleanup() {
	if conf.Conf == nil {
		return
	}
	cleanupTempFilesPreservingUploads(conf.Conf.TempDir, 0, true)
	utils.GoSafe("temp-file-cleanup", func() {
		ticker := time.NewTicker(tempCleanupScanInterval)
		defer ticker.Stop()
		for range ticker.C {
			cleanupTempFilesPreservingUploads(conf.Conf.TempDir, getTempFileCleanupRetention(), false)
		}
	})
}
