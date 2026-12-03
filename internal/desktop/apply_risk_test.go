package desktop

import (
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
)

// Apply 的风险分类（#94）：纯新增可以直接执行；有删除、修改、冲突或切换
// 已应用 Profile 时要展示预览；没有实际变化时什么都不该做。

// TestClassifyApply 表格驱动：风险分类。
func TestClassifyApply(t *testing.T) {
	cases := []struct {
		name            string
		currentBlock    string
		mergedBlock     string
		appliedProfile  string
		planProfile     string
		conflicts       []app.Conflict
		want            applyRisk
		wantDescription string
	}{
		{
			name:         "pure addition",
			currentBlock: "",
			mergedBlock:  "10.0.0.1 a.com\n",
			want:         applyRiskAdditive,
		},
		{
			name:         "addition on top of existing rules",
			currentBlock: "10.0.0.1 a.com\n",
			mergedBlock:  "10.0.0.1 a.com\n10.0.0.2 b.com\n",
			want:         applyRiskAdditive,
		},
		{
			name:         "removal",
			currentBlock: "10.0.0.1 a.com\n",
			mergedBlock:  "",
			want:         applyRiskOverwrite,
		},
		{
			name:         "changed mapping",
			currentBlock: "10.0.0.1 a.com\n",
			mergedBlock:  "10.0.0.9 a.com\n",
			want:         applyRiskOverwrite,
		},
		{
			name:         "no change at all",
			currentBlock: "10.0.0.1 a.com\n",
			mergedBlock:  "10.0.0.1 a.com\n",
			want:         applyRiskUnchanged,
		},
		{
			name:           "switching to another profile",
			currentBlock:   "10.0.0.1 a.com\n",
			mergedBlock:    "10.0.0.1 a.com\n",
			appliedProfile: "dev",
			planProfile:    "office",
			want:           applyRiskOverwrite,
		},
		{
			name:         "conflicts always need the preview",
			currentBlock: "",
			mergedBlock:  "10.0.0.1 a.com\n10.0.0.2 a.com\n",
			conflicts:    []app.Conflict{{Domain: "a.com", Lines: []int{1, 2}, IPs: []string{"10.0.0.1", "10.0.0.2"}}},
			want:         applyRiskOverwrite,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			plan := app.ApplyPlan{
				ProfileID:    testCase.planProfile,
				CurrentBlock: testCase.currentBlock,
				MergedBlock:  testCase.mergedBlock,
				Conflicts:    testCase.conflicts,
			}
			got := classifyApply(plan, testCase.appliedProfile)
			if got != testCase.want {
				t.Fatalf("classifyApply = %v, want %v", got, testCase.want)
			}
		})
	}
}

// TestClassifyApplyShowsThePreviewForCommentOnlyChanges 只改了注释也
// 是变化：写出去的文件不一样，不能悄悄丢掉用户的改动。
func TestClassifyApplyShowsThePreviewForCommentOnlyChanges(t *testing.T) {
	plan := app.ApplyPlan{
		CurrentBlock: "10.0.0.1 a.com\n",
		MergedBlock:  "10.0.0.1 a.com\n# a note\n",
	}
	if got := classifyApply(plan, "dev"); got != applyRiskOverwrite {
		t.Fatalf("classifyApply = %v, want overwrite", got)
	}
}

// TestClassifyApplyUnchangedNeedsIdenticalText 完全一样的文本才算没有
// 变化。
func TestClassifyApplyUnchangedNeedsIdenticalText(t *testing.T) {
	plan := app.ApplyPlan{
		CurrentBlock: "10.0.0.1 a.com\n",
		MergedBlock:  "10.0.0.1 a.com\n",
	}
	if got := classifyApply(plan, "dev"); got != applyRiskUnchanged {
		t.Fatalf("classifyApply = %v, want unchanged", got)
	}
}

// TestApplyRiskDescription 每个风险等级都要有一句给用户看的话。
func TestApplyRiskDescription(t *testing.T) {
	if applyRiskAdditive.describe() == "" {
		t.Fatal("the additive risk has no description")
	}
	if applyRiskOverwrite.describe() == "" {
		t.Fatal("the overwrite risk has no description")
	}
	if applyRiskUnchanged.describe() == "" {
		t.Fatal("the unchanged risk has no description")
	}
	// 描述里不能出现“删除系统已有行”这种不准确的说法：我们只管自己
	// 写的那一段，从不删系统自己的行。
	for _, risk := range []applyRisk{applyRiskAdditive, applyRiskOverwrite, applyRiskUnchanged} {
		if got := risk.describe(); containsAny(got, "system rows", "existing system lines") {
			t.Fatalf("the description talks about the system rows: %q", got)
		}
	}
}

// TestApplyRiskCounts 用于确认框：告诉用户会加几条、改几条。
func TestApplyRiskCounts(t *testing.T) {
	plan := app.ApplyPlan{
		CurrentBlock: "10.0.0.1 a.com\n",
		MergedBlock:  "10.0.0.1 a.com\n10.0.0.2 b.com\n10.0.0.3 c.com\n",
	}
	added, removed, changed := applyChangeCounts(plan)
	if added != 2 {
		t.Fatalf("added = %d, want 2", added)
	}
	if removed != 0 || changed != 0 {
		t.Fatalf("removed = %d, changed = %d", removed, changed)
	}
}

// containsAny 判断字符串里有没有这些词。
func containsAny(text string, words ...string) bool {
	for _, word := range words {
		if len(text) >= len(word) && indexOf(text, word) >= 0 {
			return true
		}
	}
	return false
}

// indexOf 是 strings.Index 的本地副本（测试文件不额外导入 strings 也能用）。
func indexOf(text, word string) int {
	for i := 0; i+len(word) <= len(text); i++ {
		if text[i:i+len(word)] == word {
			return i
		}
	}
	return -1
}
