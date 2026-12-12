package translate

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// 从独立的页行模型重建原文，防止解析和合并以同一种方式漏字。
func FuzzSourceRoundTrip(f *testing.F) {
	f.Add(" [newpage]\r\n第一行\n \n文中 [newpage] 继续\r[newpage]\n", uint16(3), uint8(1))
	f.Add(strings.Repeat("あ", 1499)+"[rb:甲>か]。"+strings.Repeat("𠀋", 1600), uint16(500), uint8(90))
	f.Add("[chapter:序]\n[pixivimage:1]\n語\n\n文", uint16(0), uint8(40))
	f.Fuzz(func(t *testing.T, text string, target uint16, window uint8) {
		if len(text) > 32768 || !utf8.ValidString(text) {
			t.Skip()
		}
		doc, err := ParseSource(text, "zh-CN")
		if err != nil {
			t.Fatal(err)
		}
		normalized := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
		pages := [][]string{nil}
		for _, line := range strings.Split(normalized, "\n") {
			if strings.TrimSpace(line) == "[newpage]" {
				pages = append(pages, nil)
			} else {
				pages[len(pages)-1] = append(pages[len(pages)-1], line)
			}
		}
		if len(doc.Pages) != len(pages) {
			t.Fatal("空页或整行分页丢失")
		}
		want := make(map[uint32][]TranslatedLine)
		for i, raw := range pages {
			page := uint32(i + 1)
			body := strings.TrimSpace(strings.Join(raw, "\n"))
			if doc.Pages[i].Page != page || doc.Pages[i].Text != body {
				t.Fatal("页号或换行归一化不符")
			}
			for line, s := range strings.Split(body, "\n") {
				if s = strings.TrimSpace(s); s != "" {
					want[page] = append(want[page], TranslatedLine{Line: uint32(line), Text: s})
				}
			}
		}
		config := ChunkConfig{TargetChars: int(target), MaxChars: int(target) + 100, ContextChars: int(window)}
		chunks, warnings := ChunkSourceWithWarnings(&doc, config)
		var drafts []Draft
		var warningsSeen int
		for i, c := range chunks {
			if len(c.Segments) == 0 || c.Order != uint32(i+1) {
				t.Fatal("空块或非连续块序")
			}
			draft := Draft{ChunkID: c.ID}
			n := 0
			for _, seg := range c.Segments {
				n += utf8.RuneCountInString(seg.Text)
				draft.Segments = append(draft.Segments, TranslatedSegment{ID: seg.ID, Text: seg.Text})
			}
			if n != int(c.Chars) {
				t.Fatal("字符计数不符")
			}
			if n > config.MaxChars {
				if len(c.Segments) != 1 || warningsSeen >= len(warnings) || warnings[warningsSeen].SegmentID != c.Segments[0].ID {
					t.Fatal("超限片段必须单独成块并报告")
				}
				warningsSeen++
			}
			drafts = append(drafts, draft)
		}
		slices.Reverse(drafts)
		if got := MergePages(chunks, drafts); warningsSeen != len(warnings) || !reflect.DeepEqual(got, want) {
			t.Fatal("改变分块和交付顺序后未能无损还原原文")
		}
	})
}

// 穷举三段原文对应的 0..5 段草稿，第四种 ID 不属于本块。
// 参照模型直接计数并比较序列，独立于校验器的匹配策略。
func TestDraftIDSequences(t *testing.T) {
	chunk := validationChunk()
	for _, id := range []string{"a", "b", "c"} {
		chunk.Segments = append(chunk.Segments, validationSegment(id, "原", SegmentKindText))
	}
	for n := 0; n <= 5; n++ {
		for code := range 1 << (2 * n) {
			var ids, unique, present string
			draft := validationDraft()
			want := map[string]int{}
			for i := range n {
				id := string("abcd"[(code>>(2*i))&3])
				if !strings.Contains(ids, id) {
					unique += id
				}
				ids += id
				draft.Segments = append(draft.Segments, TranslatedSegment{ID: id, Text: "译"})
				if id == "d" {
					want["unknown_segment:"+id]++
				}
			}
			for _, id := range []string{"a", "b", "c", "d"} {
				count := strings.Count(ids, id)
				if count > 1 {
					want["duplicate_segment:"+id]++
				}
				if id != "d" {
					if count == 0 {
						want["missing_segment:"+id]++
					} else {
						present += id
					}
				}
			}
			if unique != present {
				anchor := unique[len(unique)-1:]
				for i := range present {
					if unique[i] != present[i] {
						anchor = unique[i : i+1]
						break
					}
				}
				want["order_mismatch:"+anchor]++
			}
			got := map[string]int{}
			for _, issue := range ValidateDraft(&chunk, &draft) {
				got[issue.Kind+":"+issue.SegmentID]++
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("草稿 %q，得到 %v，期望 %v", ids, got, want)
			}
		}
	}
}

// ADR 0041 规定即使原文有零个 ruby，模型也不能凭空增加标记。
func FuzzRubyConservation(f *testing.F) {
	f.Add(uint8(0), uint8(1), false)
	f.Add(uint8(3), uint8(3), true)
	f.Fuzz(func(t *testing.T, sourceCount, translatedCount uint8, broken bool) {
		source := "文" + strings.Repeat("[rb:原>音]", int(sourceCount))
		translated := "译" + strings.Repeat("[rb:字>zi]", int(translatedCount))
		if broken {
			translated += "[rb:空>]"
		}
		chunk := validationChunk(validationSegment("a", source, SegmentKindText))
		if sourceCount != 0 {
			chunk.Segments[0].Kind = SegmentKindRuby
		}
		draft := validationDraft("a", translated)
		if hasIssue(ValidateDraft(&chunk, &draft), "ruby_markup") != (broken || sourceCount != translatedCount) {
			t.Fatal("注音标记必须数量相等且每个结构完整")
		}
		chunk.Segments[0].Kind = SegmentKindChapter
		chunk.Segments[0].Text = "[chapter:" + source + "]"
		draft.Segments[0].Text = "[chapter:" + translated + "]"
		if hasIssue(ValidateDraft(&chunk, &draft), "ruby_markup") != (broken || sourceCount != translatedCount) {
			t.Fatal("章节内的注音标记也必须保持完整")
		}
	})
}

// 收尾、早发布和单块判定对同一版审查必须一致，旧审查不能阻塞新草稿。
func TestReviewGateAgreement(t *testing.T) {
	chunk := validationChunk(validationSegment("p001-l000-s0", "原", SegmentKindText))
	draft := validationDraft("p001-l000-s0", "译")
	draft.Reviewed = true
	for _, verdict := range []ReviewVerdict{ReviewVerdictPass, ReviewVerdictNeedsFix, ""} {
		for _, severity := range []Severity{SeverityMinor, SeverityMajor, SeverityCritical} {
			for _, version := range []uint64{0, draft.Version, draft.Version + 1} {
				review := Review{ChunkID: chunk.ID, DraftVersion: version, Verdict: verdict, Issues: []Issue{{Severity: severity}}}
				want := version == draft.Version && verdict == ReviewVerdictPass && severity == SeverityMinor
				gate := GateFrom(&chunk, &draft, true, &review, true, nil, nil)
				pages := ComputeReviewedPages([]Chunk{chunk}, []Draft{draft}, []Review{review})
				status := ComputePublishStatus([]Chunk{chunk}, []Draft{draft}, []Review{review}, &GlobalReview{Passed: true})
				if gate.ReviewPass != want || (len(pages.Ready) == 1) != want || (status == PublishStatusComplete) != want {
					t.Errorf("审查 %q %s v%d，单块 %v，页 %v，收尾 %s", verdict, severity, version, gate, pages, status)
				}
			}
		}
	}
}

// 一行可以在模型请求超限后反复细分。先拆成两块，再拆左块时，
// 右块的 ID 最小，但其片段在原文中最晚。草稿返回顺序也不能影响结果。
func FuzzMergeSplitLine(f *testing.F) {
	f.Add("甲", "乙", "丙", uint32(0), uint8(0))
	f.Add("𠀋", "い", "[rb:A>B]", uint32(1000), uint8(5))
	f.Fuzz(func(t *testing.T, left, middle, right string, line uint32, order uint8) {
		var chunks []Chunk
		var drafts []Draft
		for i, text := range []string{left, middle, right} {
			id := SegmentID(1, line, uint32(i))
			chunkID := []string{"c0004", "c0005", "c0003"}[i]
			chunks = append(chunks, Chunk{ID: chunkID, Order: 1, Segments: []SourceSegment{{ID: id}}})
			drafts = append(drafts, Draft{ChunkID: chunkID, Segments: []TranslatedSegment{{ID: id, Text: text}}})
		}
		i, j := order%3, (order/3)%3
		chunks[0], chunks[i] = chunks[i], chunks[0]
		drafts[1], drafts[j] = drafts[j], drafts[1]
		pages := MergePages(chunks, drafts)
		lines := pages[1]
		if len(pages) != 1 || len(lines) != 1 || lines[0].Line != line || lines[0].Text != left+middle+right {
			t.Fatal("同一行必须按原文片段序号拼回，不能按派生块 ID 或完成顺序排列")
		}
	})
}

func BenchmarkMergePages(b *testing.B) {
	for _, tc := range []struct {
		name                string
		lines, parts, chars int
	}{
		{"novel", 5000, 1, 30},
		{"long-line", 1, 768, LongLineLimit},
	} {
		b.Run(tc.name, func(b *testing.B) {
			text := strings.Repeat("文", tc.chars)
			var chunks []Chunk
			var drafts []Draft
			for line := range tc.lines {
				for seq := range tc.parts {
					if (line*tc.parts+seq)%(3000/tc.chars) == 0 {
						n := uint32(len(chunks) + 1)
						chunks = append(chunks, Chunk{ID: formatChunkID(n), Order: n})
						drafts = append(drafts, Draft{ChunkID: formatChunkID(n)})
					}
					i := len(chunks) - 1
					id := SegmentID(1, uint32(line), uint32(seq))
					chunks[i].Segments = append(chunks[i].Segments, SourceSegment{ID: id, Text: text})
					drafts[i].Segments = append(drafts[i].Segments, TranslatedSegment{ID: id, Text: text})
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				MergePages(chunks, drafts)
			}
		})
	}
}

func BenchmarkValidateDraft(b *testing.B) {
	for _, n := range []int{100, 3000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var chunk Chunk
			var draft Draft
			for i := range n {
				id := SegmentID(1, uint32(i), 0)
				chunk.Segments = append(chunk.Segments, SourceSegment{ID: id, Text: "あ", Kind: SegmentKindText})
				draft.Segments = append(draft.Segments, TranslatedSegment{ID: id, Text: "啊"})
			}
			b.ReportAllocs()
			for b.Loop() {
				if issues := ValidateDraft(&chunk, &draft); issues != nil {
					b.Fatal(issues[0].Kind)
				}
			}
		})
	}
}

func BenchmarkPrepareSource(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"novel", strings.Repeat("一行目、二行目。変わらないこと。\n\n[rb:世界>せかい]が広い。\n", 5000)},
		{"short-pages", strings.Repeat("文\n[newpage]\n", 5000)},
		{"long-line", strings.Repeat("一つの長い文章。", 50000)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				doc, err := ParseSource(tc.text, "zh-CN")
				if err != nil {
					b.Fatal(err)
				}
				ChunkSource(&doc, DefaultChunkConfig())
			}
		})
	}
}
