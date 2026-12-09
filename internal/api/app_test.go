package api

import (
	"context"
	"testing"
)

func TestOpenExternalOnlyAcceptsHTTPURLs(t *testing.T) {
	var opened string
	service := NewApp(WithAppOpener(func(url string) error {
		opened = url
		return nil
	}))

	valid := "https://example.com/works/123?tab=info#top"
	if err := service.OpenExternal(context.Background(), valid); err != nil {
		t.Fatalf("合法 https 外链被拒绝: %v", err)
	}
	if opened != valid {
		t.Fatalf("外链未被原样交给宿主: %q", opened)
	}

	cases := []string{
		"",
		"   https://example.com",
		"file:///C:/Windows/System32/calc.exe",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"https://user:pass@example.com/",
		"https:///missing-host",
		"not a url",
	}
	for _, raw := range cases {
		opened = ""
		err := service.OpenExternal(context.Background(), raw)
		if err == nil {
			t.Fatalf("非法外链 %q 未被拒绝", raw)
		}
		if opened != "" {
			t.Fatalf("非法外链 %q 仍被交给宿主: %q", raw, opened)
		}
	}
}

func TestSetThemeRejectsUnknownSource(t *testing.T) {
	var applied string
	service := NewApp(WithAppThemeSetter(func(source string) error {
		applied = source
		return nil
	}))
	for _, source := range []string{"light", "dark", "auto"} {
		if err := service.SetTheme(context.Background(), source); err != nil {
			t.Fatalf("主题 %s 被拒绝: %v", source, err)
		}
		if applied != source {
			t.Fatalf("主题 %s 未交给宿主，得到 %s", source, applied)
		}
	}
	applied = ""
	if err := service.SetTheme(context.Background(), "sepia"); err == nil {
		t.Fatal("未知主题未被拒绝")
	}
	if applied != "" {
		t.Fatalf("未知主题仍被交给宿主: %q", applied)
	}
}

func TestVersionAndExitUseInjectedHostHooks(t *testing.T) {
	exited := false
	service := NewApp(
		WithAppVersionSource(func() string { return "1.3.11" }),
		WithAppExit(func() { exited = true }),
	)
	version, err := service.Version(context.Background())
	if err != nil {
		t.Fatalf("读取版本失败: %v", err)
	}
	if version != "1.3.11" {
		t.Fatalf("版本来源未生效: %q", version)
	}
	if err := service.Exit(context.Background()); err != nil {
		t.Fatalf("退出失败: %v", err)
	}
	if !exited {
		t.Fatal("退出动作未交给宿主")
	}
}
