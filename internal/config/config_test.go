package config

import (
	"maps"
	"testing"
)

func TestRename(t *testing.T) {
	var c Config
	c.Rename("山田", "山田さん")
	c.Rename("山田さん", "山田 太郎")
	if got := c.Renamed("山田"); got != "山田 太郎" {
		t.Errorf("改过两次，最早的名字也应指向最新的: %q", got)
	}
	if got := c.Renamed("客户反馈"); got != "客户反馈" {
		t.Errorf("没改过的原样返回: %q", got)
	}
	c.Rename("山田 太郎", "山田")
	if want := map[string]string{"山田さん": "山田", "山田 太郎": "山田"}; !maps.Equal(c.SourceRenames, want) {
		t.Errorf("改回原名后中间用过的名字都指回原名，不留下 A→A: %v", c.SourceRenames)
	}
}

func TestDrop(t *testing.T) {
	var c Config
	c.Rename("山田", "山田さん")
	c.Drop("山田さん")
	if got := c.Renamed("山田さん"); got != "" {
		t.Errorf("删掉的名字应返回空: %q", got)
	}
	if got := c.Renamed("山田"); got != "" {
		t.Errorf("以前改成删掉的名字的，也一起删掉: %q", got)
	}
	c.Rename("鈴木", "山田さん")
	if got := c.Renamed("山田さん"); got != "山田さん" {
		t.Errorf("删掉的名字又被选作新名字，应重新启用: %q", got)
	}
	if got := c.Renamed("鈴木"); got != "山田さん" {
		t.Errorf("改名照常记下: %q", got)
	}
}
