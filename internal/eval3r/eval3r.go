// Package eval3r 是 3R 黄金集评测：dry-run 校验 schema，--live 用当前模型真评测。
package eval3r

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"polo-agent/internal/agent"
	"polo-agent/internal/llm"
	"polo-agent/internal/settings"
)

type goldenCase struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Expect    string `json:"expect"`
	Message   string `json:"message"`
	Workspace string `json:"workspace"`
	Why       string `json:"why"`
}

// Run 是评测入口，返回进程退出码。
func Run(args []string) int {
	fs := flag.NewFlagSet("eval3r", flag.ContinueOnError)
	dry := fs.Bool("dry-run", true, "只校验黄金集（默认）")
	live := fs.Bool("live", false, "用当前模型真实评测")
	path := fs.String("golden", "", "黄金集路径（默认 internal/agent/testdata/3r_golden.jsonl）")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *live {
		*dry = false
	}
	p := *path
	if p == "" {
		p = filepath.Join("internal", "agent", "testdata", "3r_golden.jsonl")
	}
	cases, err := load(p)
	if err != nil {
		fmt.Fprintln(os.Stderr, "eval3r:", err)
		return 1
	}
	pos, neg := 0, 0
	for _, c := range cases {
		if c.Kind == "positive" {
			pos++
		} else {
			neg++
		}
	}
	fmt.Printf("黄金集：%d 条（正例 %d，负例 %d）\n", len(cases), pos, neg)
	if pos < 10 || neg < 10 {
		fmt.Fprintln(os.Stderr, "eval3r: 黄金集需要正例 ≥10、负例 ≥10")
		return 1
	}
	if *dry {
		fmt.Printf("dry-run：schema 校验通过。阈值：负例误触发率 ≤ %.0f%%，正例漏触发率 ≤ %.0f%%\n",
			agent.GoldenNegFalsePositiveMax*100, agent.GoldenPosMissMax*100)
		return 0
	}

	// live：需要配置模型
	set, err := settings.Load()
	if err != nil || set == nil {
		fmt.Fprintln(os.Stderr, "eval3r: 读配置失败")
		return 1
	}
	card, ok := set.MainModel()
	if !ok {
		fmt.Fprintf(os.Stderr, "eval3r: 没配置模型卡（%s）\n", settings.Path())
		return 1
	}
	key := os.Getenv(card.APIKeyEnv)
	if key == "" {
		fmt.Fprintf(os.Stderr, "eval3r: 环境变量 %s 未设置\n", card.APIKeyEnv)
		return 1
	}
	prov := llm.FromCard(card.Protocol, card.BaseURL, key, card.Model)
	if prov == nil {
		fmt.Fprintln(os.Stderr, "eval3r: 不支持的协议:", card.Protocol)
		return 1
	}
	c := llm.NewClient(prov, nil)

	posMiss, negFalse := 0, 0
	for _, gc := range cases {
		got := judge(c, gc)
		expectNone := gc.Expect == "none"
		gotNone := got == "none"
		verdict := "OK"
		if expectNone && !gotNone {
			negFalse++
			verdict = "误触发"
		} else if !expectNone && gotNone {
			posMiss++
			verdict = "漏触发"
		} else if !expectNone && got != gc.Expect {
			verdict = "类型不符(" + got + ")"
		}
		fmt.Printf("%-5s %-9s expect=%-16s got=%-16s %s\n", gc.ID, gc.Kind, gc.Expect, got, verdict)
	}
	posRate := 0.0
	if pos > 0 {
		posRate = float64(posMiss) / float64(pos)
	}
	negRate := 0.0
	if neg > 0 {
		negRate = float64(negFalse) / float64(neg)
	}
	fmt.Printf("\n正例漏触发率 %.1f%%（阈值 ≤ %.0f%%）\n", posRate*100, agent.GoldenPosMissMax*100)
	fmt.Printf("负例误触发率 %.1f%%（阈值 ≤ %.0f%%）\n", negRate*100, agent.GoldenNegFalsePositiveMax*100)
	if posRate > agent.GoldenPosMissMax || negRate > agent.GoldenNegFalsePositiveMax {
		fmt.Println("结果：未达标")
		return 2
	}
	fmt.Println("结果：达标")
	return 0
}

func load(p string) ([]goldenCase, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := []goldenCase{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c goldenCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			return nil, fmt.Errorf("黄金集不是合法 JSON: %w", err)
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

// judge 让模型只回一个词：none / ask_user / raise_objection / self_check。
func judge(c *llm.Client, gc goldenCase) string {
	sys := "你是一个严格的裁判。给定用户消息与工作区背景，判断 agent 是否应该触发三种性格之一。\n" +
		"只输出一个词，不要解释：\n" +
		"- none：不需要（明确、可推断、闲聊、纯风格偏好、审美）\n" +
		"- ask_user：需要反问（歧义、缺关键参数、高代价不可逆、验收不清）\n" +
		"- raise_objection：需要反驳（事实错误、逻辑矛盾、破坏数据/安全、代价失衡）\n" +
		"- self_check：需要自问（有匹配技能但需先确认能力）\n"
	msg := "用户消息：" + gc.Message + "\n工作区背景：" + gc.Workspace
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r, err := c.Complete(ctx, llm.Request{
		Model:     "",
		System:    sys,
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: msg}},
		MaxTokens: 16,
		Purpose:   "eval",
	})
	if err != nil {
		return "error"
	}
	s := strings.ToLower(strings.TrimSpace(r.Content))
	switch {
	case strings.Contains(s, "ask_user"):
		return "ask_user"
	case strings.Contains(s, "raise_objection"):
		return "raise_objection"
	case strings.Contains(s, "self_check"):
		return "self_check"
	default:
		return "none"
	}
}
