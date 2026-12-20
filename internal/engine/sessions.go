package engine

import (
	"fmt"
	"regexp"
	"strings"

	"polo-agent/internal/protocol"
	"polo-agent/internal/store"
)

// 会话管理（重命名 / 删除 / 自动起名）。
//
// 自动起名不用模型：起标题要快、要免费、要可预测，多一次请求既慢又花钱，
// 而「第一句话最有信息量」这件事九十以上都成立。规则只有四条：
// 斜杠命令取描述 → 去掉开头客套与 markdown 噪音 → 按句末标点断句 → 超长截断。
// （规则与 RemindAI V2.0 的 core/title.ts 对齐，行为一致才好对比。）

var (
	// 开头的客套/指令词 —— 删掉之后才是「用户到底要什么」
	titleLeadingFiller = []*regexp.Regexp{
		regexp.MustCompile(`^(?:麻烦|劳驾|辛苦)?(?:你|您)?(?:帮我|帮忙|帮|给我|替我)`),
		regexp.MustCompile(`^(?:请|麻烦|辛苦)(?:你|您)?(?:帮我|帮忙)?`),
		regexp.MustCompile(`^(?:我想|我需要|我要|想要|想要你)`),
		regexp.MustCompile(`^(?:能不能|可不可以|能否|可以|能)`),
		regexp.MustCompile(`(?i)^(?:先|just|please)\s*`),
	}
	// 标题两端该剥掉的碎屑（用户复制的文本经常带着括号 / 句读 / 省略号）
	titleJunkChars = " \t\u3000，,。.、；;：:（）()《》「」『』[]【】\"'’‘“”…"

	// 结尾的语气词，留着标题会显得拖沓
	titleTrailingNoise = regexp.MustCompile(`[。！？!?，,、；;：:\s…··]+$`)
	// 只剩客套词，等于没内容
	titleOnlyFiller = regexp.MustCompile(`^(?:帮我|帮忙|帮|给我|请|麻烦|我想|我要|看看|试试)$`)

	titleCodeBlock  = regexp.MustCompile("(?s)```.*?```")
	titleInlineCode = regexp.MustCompile("`([^`]+)`")
	titleImage      = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	titleLink       = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	titleURL        = regexp.MustCompile(`https?://\S+`)
	titleHeading    = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	titleMarkup     = regexp.MustCompile(`[*_~>]+`)
	titleSpaces     = regexp.MustCompile(`\s+`)
	titleSlashSplit = regexp.MustCompile(`\s+`)
	titleSentence   = regexp.MustCompile(`[。！？!?；;\n]`)
)

// DefaultSessionTitle 是新建会话的默认标题。
const DefaultSessionTitle = store.DefaultSessionTitle

// AutoTitle 从第一句用户输入里取出会话标题。
// 取不出有信息量的内容时返回 fallback（一般是「新会话」）。
func AutoTitle(raw string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 18
	}
	text := strings.TrimSpace(raw)
	if text == "" {
		return DefaultSessionTitle
	}

	// 1) 斜杠命令：取命令后的描述；没有描述就退回命令名本身
	if strings.HasPrefix(text, "/") {
		parts := titleSlashSplit.Split(strings.TrimSpace(text), -1)
		var desc string
		if len(parts) > 1 {
			desc = strings.TrimSpace(strings.Join(parts[1:], " "))
		}
		if desc == "" {
			label := []rune(parts[0])
			if len(label) > maxChars {
				label = label[:maxChars]
			}
			if s := strings.TrimSpace(string(label)); s != "" {
				return s
			}
			return DefaultSessionTitle
		}
		text = desc
	}

	// 2) 清洗 + 去客套（可能叠了好几层，比如「麻烦你帮我写…」）
	text = strings.TrimSpace(titleSpaces.ReplaceAllString(titleStripMarkdown(text), " "))
	text = strings.TrimLeft(text, titleJunkChars)
	for i := 0; i < 3; i++ {
		changed := false
		for _, re := range titleLeadingFiller {
			next := strings.TrimSpace(re.ReplaceAllString(text, ""))
			if next != text && len([]rune(next)) > 0 {
				text = next
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	// 3) 按第一个句末标点断句（逗号不算，否则「帮我分析这个表格」会被切坏）
	if loc := titleSentence.FindStringIndex(text); loc != nil && loc[0] > 0 && loc[0] <= maxChars*2 {
		text = text[:loc[0]]
	}

	text = strings.TrimSpace(titleTrailingNoise.ReplaceAllString(text, ""))
	// 只剩客套词或短到一个字，等于没内容
	if len([]rune(text)) < 2 || titleOnlyFiller.MatchString(text) {
		return DefaultSessionTitle
	}

	// 4) 截断（按字符数，不切坏代理对）
	chars := []rune(text)
	if len(chars) > maxChars {
		return string(chars[:maxChars]) + "…"
	}
	return text
}

func titleStripMarkdown(text string) string {
	text = titleCodeBlock.ReplaceAllString(text, " ")
	text = titleInlineCode.ReplaceAllString(text, "$1")
	text = titleImage.ReplaceAllString(text, " ")
	text = titleLink.ReplaceAllString(text, "$1")
	text = titleURL.ReplaceAllString(text, " ")
	text = titleHeading.ReplaceAllString(text, "")
	text = titleMarkup.ReplaceAllString(text, " ")
	return text
}

// maybeAutoTitle 在第一句用户消息进来时自动给会话起名。
// 只在标题还是默认值（或空）时动手，之后绝不覆盖用户/模型起过的名字。
func (e *Engine) maybeAutoTitle(sessionID, text string) {
	if e.st == nil || sessionID == "" {
		return
	}
	se, err := e.st.GetSession(sessionID)
	if err != nil || se == nil {
		return
	}
	if strings.TrimSpace(se.Title) != "" && se.Title != DefaultSessionTitle {
		return
	}
	title := AutoTitle(text, 18)
	if title == "" || title == DefaultSessionTitle {
		return
	}
	if err := e.st.RenameSession(sessionID, title); err != nil {
		return
	}
	e.emitSessionUpdated(sessionID, title)
}

// emitSessionUpdated 把标题/时间变化播给 UI。
func (e *Engine) emitSessionUpdated(sessionID, title string) {
	e.Emit(protocol.LaneChat, sessionID, "", protocol.EvSessionUpdated, map[string]any{
		"sessionId": sessionID, "title": title,
	})
}

// RenameSession 改会话标题（用户手改）。
func (e *Engine) RenameSession(sessionID, title string) error {
	if e.st == nil {
		return fmt.Errorf("存储未就绪")
	}
	title = strings.TrimSpace(title)
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("sessionId 为空")
	}
	if len([]rune(title)) > 120 {
		title = string([]rune(title)[:120])
	}
	if title == "" {
		title = DefaultSessionTitle
	}
	if err := e.st.RenameSession(sessionID, title); err != nil {
		return err
	}
	e.emitSessionUpdated(sessionID, title)
	return nil
}

// DeleteSession 删掉一个会话：先停掉它的 Run，再清内存态与落库数据。
func (e *Engine) DeleteSession(sessionID string) error {
	if e.st == nil {
		return fmt.Errorf("存储未就绪")
	}
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("sessionId 为空")
	}
	if sc := e.sessionOf(sessionID); sc != nil {
		sc.cancelAll()
		e.mu.Lock()
		delete(e.sessions, sessionID)
		if e.currentSession == sessionID {
			e.currentSession = ""
		}
		e.mu.Unlock()
	}
	if err := e.st.DeleteSession(sessionID); err != nil {
		return err
	}
	return nil
}

// BackfillSessionTitles 给「标题还是默认值」的老会话补一个标题（按第一句用户消息）。
// 只读一次，打开工作区时调；补完立刻广播 session.updated，左侧列表就地变。
func (e *Engine) BackfillSessionTitles() int {
	if e.st == nil {
		return 0
	}
	cs, err := e.st.SessionsNeedingTitle()
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range cs {
		title := AutoTitle(c.Text, 18)
		if title == "" || title == DefaultSessionTitle {
			continue
		}
		if err := e.st.RenameSession(c.ID, title); err != nil {
			continue
		}
		e.emitSessionUpdated(c.ID, title)
		n++
	}
	return n
}
