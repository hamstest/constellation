package runner

import (
	"fmt"
	"strings"
)

// executionPreamble は入力の先頭に必ず置く固定文(design-c2 §単発実行の固定文・I-0020)。
// runner は非対話の単発実行しかしない — アダプタプロセスの stdin は input.md で閉じるため、
// モデルが質問や承認要求を出力しても応答する相手がいない。それを知らせずに走らせると
// 「確認します」で止まった出力が succeeded として記録される(実運用で観測)。
const executionPreamble = `# 実行条件

これは単発の非対話実行である。質問・確認・承認要求はできない(出力しても誰も応答しない)。
不明点は依頼(契約)の範囲内で自分で判断して進め、最後まで自律的に完遂すること。
終了前に workspace の .constellation/result.json へ成果を JSON で書くこと。最小形は {"summary":"非空の要約"}。任意で judgments、acceptance、next_attention、findings、bugs、blocked を含められる。findings/bugs は文字列または {title,detail} の配列、blocked は {reason,options:[{label,recommended}]} とする。
終了する前に、必ず出力契約のセクションをすべて出力すること。
判断や作業を進められない事情があるときも、黙って止まらず出力契約の形式で報告して終えること。
`

func knowledgeBlock(knowledge *KnowledgeRecord, bodies map[string]string) string {
	if knowledge == nil {
		return ""
	}
	lines := []string{}
	if len(knowledge.Entries) > 0 {
		lines = append(lines, "次の知識が選択されている。作業前に目を通すこと。", "")
		for _, entry := range knowledge.Entries {
			name, _ := entry.stringField("name")
			description := ""
			if text, ok := entry.stringField("description"); ok {
				description = ": " + text
			}
			lines = append(lines, fmt.Sprintf("- %s%s", name, description))
		}
	}
	// mode=full(inject=always)のエントリは目次だけでなく本文全文を必ず埋め込む。
	// always の存在理由は agent が能動的に取得しなくても必ず注入されることなので、
	// 目次への掲載だけでは足りない(design-c2/c3、knowledge.go resolveKnowledgeBodies)。
	for _, entry := range knowledge.Entries {
		mode, _ := entry.stringField("mode")
		if mode != "full" {
			continue
		}
		name, _ := entry.stringField("name")
		body, ok := bodies[name]
		if !ok || body == "" {
			// 読めなかった分は resolveKnowledgeBodies 側で warnings に積んでいる。
			// ここでは目次のみのフォールバックとして扱う(ソフト依存)。
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, fmt.Sprintf("### %s", name), "", body)
	}
	if knowledge.Text != nil && *knowledge.Text != "" {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, *knowledge.Text)
	}
	if len(lines) == 0 {
		return ""
	}
	return "# 知識\n\n" + strings.Join(lines, "\n") + "\n"
}

func outputContractBlock(names []string) string {
	lines := []string{
		"# 出力契約",
		"",
		"最終出力には、次のセクションを `## <名前>` の見出しでこの順に必ず含めること。",
		"",
	}
	for _, name := range names {
		if name == blockedSection {
			continue
		}
		lines = append(lines, fmt.Sprintf("- `## %s`", name))
	}
	if contains(names, blockedSection) {
		lines = append(lines, fmt.Sprintf("- `## %s`", blockedSection), "")
		lines = append(lines, fmt.Sprintf(
			"`## %s` は、判断や作業を進められない事情があるときだけ内容を書く。", blockedSection)+
			"その理由と、取りうる選択肢を 2〜3 個、どれを推奨するかを明示して書くこと。"+
			"進められるなら「なし」とだけ書く。")
	}
	return strings.Join(lines, "\n") + "\n"
}

// composeInput は 実行条件(固定 preamble) + 契約 + 知識ヒント + 出力契約の指示 を合成する。
// knowledgeBodies は mode=full エントリの name -> 本文全文(knowledge.go resolveKnowledgeBodies)。
func composeInput(contract string, outputContract []string, knowledge *KnowledgeRecord, knowledgeBodies map[string]string) string {
	blocks := []string{
		executionPreamble,
		"# 依頼\n\n" + strings.TrimSpace(contract) + "\n",
		knowledgeBlock(knowledge, knowledgeBodies),
		outputContractBlock(outputContract),
	}
	kept := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block != "" {
			kept = append(kept, block)
		}
	}
	return strings.Join(kept, "\n")
}

func composeResumeInput(contract string, round int) string {
	return fmt.Sprintf("\n\n---\n\n# 追送 %d\n\n%s\n", round, strings.TrimSpace(contract))
}
