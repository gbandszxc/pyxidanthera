package creds

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// 任意有效 UTF-8 输入都能还原，每片是能装进字节上限的最长完整前缀。
func FuzzShardBoundaries(f *testing.F) {
	f.Add("", uint16(0))
	f.Add("甲乙𠀋Zあ", uint16(1))
	f.Add("名𠀋A名𠀋A", uint16(4))
	f.Fuzz(func(t *testing.T, input string, n uint16) {
		if len(input) > 1<<16 || !utf8.ValidString(input) {
			t.Skip()
		}
		limit := 4 + int(n)%4096
		parts := chunkPayload(input, limit)
		if strings.Join(parts, "") != input {
			t.Fatal("分片拼接后不一致")
		}
		for i, p := range parts {
			if len(p) == 0 || len(p) > limit || !utf8.ValidString(p) {
				t.Fatalf("分片 %d 长度或编码无效", i)
			}
			if i+1 < len(parts) {
				_, size := utf8.DecodeRuneInString(parts[i+1])
				if len(p)+size <= limit {
					t.Fatal("出现可合并的短片")
				}
			}
		}
	})
}

// 只用内存替身，覆盖单条、分片、旧布局迁移、重复读取与缩短重写。
func TestMigrationShardBoundaries(t *testing.T) {
	for _, unit := range []string{"A", "字", "𠀋", "A字𠀋"} {
		for _, delta := range []int{-1, 0, 1, shardLimit, shardLimit * 2} {
			store, legacy := newFakeStore(), newFakeLegacy()
			const service = "unit.cookies"
			const prefix = `{"sample":"`
			n := shardLimit - len(prefix) - 2 + delta
			value := strings.Repeat(unit, n/len(unit)) + strings.Repeat("a", n%len(unit))
			raw := prefix + value + `"}`
			parts := chunkPayload(raw, shardLimit)
			if len(parts) == 1 {
				legacy.set(service, CookiesAccount, raw)
			} else {
				legacy.set(service, CookiesAccount, string(marshalShardHeader(len(parts))))
				for i, part := range parts {
					legacy.set(service, partAccount(CookiesAccount, i+1), part)
				}
			}
			cs := newCookieStore(store, service, CookiesAccount, legacy)
			got, err := cs.Load()
			if err != nil || got["sample"] != value {
				t.Fatalf("旧布局迁移失败，长度 %d", n)
			}
			got["sample"] = "mutated"
			again, err := cs.Load()
			if err != nil || again["sample"] != value || legacy.readCount(service, CookiesAccount) != 1 {
				t.Fatal("缓存被调用方修改或重复授权读取")
			}
			cold := newCookieStore(store, service, CookiesAccount, legacy)
			reloaded, err := cold.Load()
			if err != nil || !reflect.DeepEqual(reloaded, again) || legacy.readCount(service, CookiesAccount) != 1 {
				t.Fatal("重新打开后再次迁移或值发生变化")
			}
			if err := cold.Save(map[string]string{"sample": "short"}); err != nil || len(store.keys()) != 1 {
				t.Fatal("缩短重写残留分片")
			}
			if err := cold.Clear(); err != nil || len(store.keys()) != 0 {
				t.Fatal("清除后仍有残留")
			}
		}
	}
}

func BenchmarkChunkPayload(b *testing.B) {
	for _, sample := range []struct{ name, payload string }{
		{"typical", strings.Repeat("x", 1800)},
		{"mixed", strings.Repeat("x字𠀋", 1800)},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if len(chunkPayload(sample.payload, shardLimit)) == 0 {
					b.Fatal("非空负载丢失")
				}
			}
		})
	}
}
