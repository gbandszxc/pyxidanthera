package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/gbandszxc/pyxidanthera/internal/paths"
	"github.com/gbandszxc/pyxidanthera/internal/store"
)

const legacyImportStage = ".legacy-import"

// OfferLegacyImport 在打开新版设置和数据库之前询问是否导入。
func OfferLegacyImport(ctx context.Context, destination paths.Paths) error {
	err := prepareLegacyImport(ctx, destination, paths.LegacyCandidates(), func(source paths.Paths) (bool, error) {
		result, err := mygo.Dialog.Message(mygo.MessageOptions{
			Type:          mygo.MessageQuestion,
			Title:         "Pyxidanthera",
			Message:       "检测到 Pixiv Tool 的旧数据，是否一键导入？",
			Detail:        fmt.Sprintf("将复制设置、历史记录和译文。请先退出旧版。导入后请重新登录并填写凭据。\n\n旧数据：%s\n旧设置：%s", source.DataDir, source.ConfigDir),
			Buttons:       []string{"一键导入", "跳过"},
			DefaultButton: 1,
			CancelButton:  1,
		})
		return result.Button == 0, err
	})
	if err != nil {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{
			Type:    mygo.MessageError,
			Title:   "Pyxidanthera",
			Message: "旧数据导入失败",
			Detail:  fmt.Sprintf("%v\n\n请确认旧版已退出，且可以读写相关目录，然后重新启动 Pyxidanthera。", err),
		})
	}
	return err
}

func prepareLegacyImport(ctx context.Context, destination paths.Paths, candidates []paths.Paths, confirm func(paths.Paths) (bool, error)) error {
	staged := paths.Paths{
		DataDir:   filepath.Join(destination.DataDir, legacyImportStage),
		ConfigDir: filepath.Join(destination.ConfigDir, legacyImportStage),
	}
	ready := filepath.Join(staged.DataDir, "ready")
	if _, err := os.Stat(ready); err == nil {
		return publishLegacyImport(staged, destination)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, path := range legacyImportFiles(destination) {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return err // 已初始化的目录不与旧版合并。
		}
	}
	for _, source := range candidates {
		if !hasLegacyData(source) {
			continue
		}
		accepted, err := confirm(source)
		if err != nil || !accepted {
			return err
		}
		if err := stageLegacyImport(ctx, source, staged, ready); err != nil {
			return err
		}
		return publishLegacyImport(staged, destination)
	}
	return nil
}

func legacyImportFiles(p paths.Paths) []string {
	return []string{p.SettingsFile(), p.TranslationsDir(), p.DBFile()}
}

func hasLegacyData(p paths.Paths) bool {
	for _, path := range []string{p.DBFile(), p.SettingsFile()} {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return true
		}
	}
	info, err := os.Lstat(p.TranslationsDir())
	if err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(p.TranslationsDir())
	return err == nil && len(entries) > 0
}

func stageLegacyImport(ctx context.Context, source, staged paths.Paths, ready string) error {
	// 未写入 ready 的暂存数据可能来自上一次中断，重新复制即可。
	for _, dir := range []string{staged.DataDir, staged.ConfigDir} {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	targets := legacyImportFiles(staged)
	for i, path := range legacyImportFiles(source) {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		switch path {
		case source.SettingsFile():
			if !info.Mode().IsRegular() {
				return fmt.Errorf("旧设置文件类型不支持：%s", path)
			}
			err = copyLegacySettings(path, targets[i])
		case source.TranslationsDir():
			if !info.IsDir() {
				return fmt.Errorf("旧译文目录类型不支持：%s", path)
			}
			err = os.CopyFS(targets[i], os.DirFS(path))
		case source.DBFile():
			if !info.Mode().IsRegular() {
				return fmt.Errorf("旧数据库文件类型不支持：%s", path)
			}
			err = store.Snapshot(ctx, path, targets[i])
		}
		if err != nil {
			return fmt.Errorf("读取旧数据 %s：%w", path, err)
		}
	}
	return os.WriteFile(ready, nil, 0o600)
}

func copyLegacySettings(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func publishLegacyImport(staged, destination paths.Paths) error {
	targets := legacyImportFiles(destination)
	// 各项在目标所在文件系统内改名。中断后，已发布的项不再出现在暂存目录中。
	for i, path := range legacyImportFiles(staged) {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if _, err := os.Lstat(targets[i]); err == nil {
			return fmt.Errorf("导入目标已存在：%s", targets[i])
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Rename(path, targets[i]); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(staged.ConfigDir); err != nil {
		return err
	}
	return os.RemoveAll(staged.DataDir)
}
