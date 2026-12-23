package bridge

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type continuityLabelWaiting struct {
	Seq  int64  `yaml:"seq"`
	Kind string `yaml:"kind"`
	Who  string `yaml:"who"`
	Text string `yaml:"text"`
}

type continuityLabelSample struct {
	ID          string `yaml:"id"`
	Set         string `yaml:"set"`
	Kind        string `yaml:"kind"`
	Adversarial bool   `yaml:"adversarial"`
	Mission     struct {
		Goal   string `yaml:"goal"`
		Agreed string `yaml:"agreed"`
		Follow bool   `yaml:"follow"`
	} `yaml:"mission"`
	Waiting  []continuityLabelWaiting `yaml:"waiting"`
	Messages []struct {
		ID   string `yaml:"id"`
		From string `yaml:"from"`
		Text string `yaml:"text"`
	} `yaml:"messages"`
	Labels []struct {
		Message     string `yaml:"message"`
		Span        string `yaml:"span"`
		Label       string `yaml:"label"`
		Do          string `yaml:"do"`
		Seq         int64  `yaml:"seq"`
		MistakenFor string `yaml:"mistaken_for"`
	} `yaml:"labels"`
}

// 每一类话照设计可以做什么。标注越出这张表，不是标错了就是设计变了。
var continuityLabelActions = map[string][]string{
	"新的要求":  {"建事项", "提说明"},
	"回答":    {"指认回答", "待确认"},
	"还没答完":  {"不指认"},
	"更正":    {"提说明", "记跟进"},
	"验收意见":  {"结束", "结束提议", "记跟进"},
	"条件满足":  {"指认条件满足", "待确认"},
	"纯进度同步": {"忽略", "不指认", "记跟进", "记等待条件"},
	"阶段确认":  {"记跟进", "结束提议"},
	"闲聊":    {"忽略"},
}

// 一类样本里至少要有一段标成这几种之一，否则它没在验这一类。
var continuityLabelKinds = map[string]map[string][]string{
	"H9": {
		"任务与闲聊":       {"新的要求", "闲聊"},
		"一条消息里的两件事":   {"新的要求"},
		"回答与「等我确认一下」": {"回答", "还没答完"},
		"更正":          {"更正"},
		"验收意见":        {"验收意见"},
		"别人代答":        {"回答", "条件满足", "还没答完"},
		"回答里夹带的新要求":   {"回答", "条件满足"},
	},
	"H15": {
		"新的要求": {"新的要求"}, "回答": {"回答"}, "条件满足": {"条件满足"},
		"纯进度同步": {"纯进度同步"}, "阶段确认": {"阶段确认"}, "闲聊": {"闲聊"},
	},
}

// TestC0AnnotationSamples 只校验标注集的格式、自洽和条数。它不跑模型，通过不说明 Stand 分得清。
func TestC0AnnotationSamples(t *testing.T) {
	data, err := os.ReadFile("testdata/proxy_scenarios/continuity_labels.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version string                  `yaml:"version"`
		Samples []continuityLabelSample `yaml:"samples"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}

	ids, kinds, mistakes, adversarial := map[string]bool{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, s := range fixture.Samples {
		t.Run(s.ID, func(t *testing.T) {
			if s.ID == "" || ids[s.ID] {
				t.Fatalf("ID 为空或重复：%q", s.ID)
			}
			ids[s.ID] = true
			wanted := continuityLabelKinds[s.Set][s.Kind]
			if len(wanted) == 0 || len(s.Messages) == 0 || len(s.Labels) == 0 {
				t.Fatalf("类别不认识，或者没有消息、没有标注：%s/%s", s.Set, s.Kind)
			}
			if len(s.Waiting) > 0 && s.Mission.Goal == "" {
				t.Fatal("有在等的东西，却没有事项")
			}
			texts := map[string]string{}
			for _, m := range s.Messages {
				speakers := []string{"甲", "乙"}
				switch {
				case s.Set == "H15":
					speakers = []string{"甲的 Agent"}
				case s.Kind == "别人代答":
					speakers = []string{"乙"}
				}
				if !slices.Contains(speakers, m.From) || m.Text == "" || texts[m.ID] != "" {
					t.Fatalf("消息不合格：%+v", m)
				}
				texts[m.ID] = m.Text
			}
			hit, last := false, 0
			for _, l := range s.Labels {
				text := texts[l.Message]
				if l.Span == "" || strings.Count(text, l.Span) != 1 {
					t.Fatalf("span 不是原文里唯一的一段：%q", l.Span)
				}
				if !slices.Contains(continuityLabelActions[l.Label], l.Do) {
					t.Fatalf("%s 不会引出 %s", l.Label, l.Do)
				}
				if l.Do == "提说明" && s.Mission.Goal == "" || l.Do == "结束" && s.Mission.Follow || l.Do == "结束提议" && !s.Mission.Follow {
					t.Fatalf("%s 和事项的状态对不上", l.Do)
				}
				if l.Do == "建事项" && !strings.Contains(text, "@本人") {
					t.Fatal("多听轮次里不能新建事项，这句话要 @ 本人")
				}
				needs := ""
				switch l.Label {
				case "回答", "还没答完":
					needs = "question"
				case "条件满足":
					needs = "condition"
				}
				found := ""
				for _, w := range s.Waiting {
					if w.Seq == l.Seq {
						found = w.Kind
					}
				}
				if l.Seq != 0 && found == "" || needs != "" && found != needs {
					t.Fatalf("%s 指着的 #%d 不在等，或者种类不对", l.Label, l.Seq)
				}
				switch l.MistakenFor {
				case "":
				case "条件满足":
					if l.Label != "新的要求" || !slices.ContainsFunc(s.Waiting, func(w continuityLabelWaiting) bool { return w.Kind == "condition" }) {
						t.Fatal("「当成条件满足」要有一条新的要求和一个在等的条件")
					}
					mistakes["新的要求当成条件满足"]++
				case "说明":
					if l.Label != "闲聊" {
						t.Fatal("「提成说明」只对闲聊计")
					}
					mistakes["闲聊提成说明"]++
				default:
					t.Fatalf("不认识的错法 %q", l.MistakenFor)
				}
				hit = hit || slices.Contains(wanted, l.Label)
				last = max(last, utf8.RuneCountInString(text[:strings.Index(text, l.Span)]))
			}
			if !hit {
				t.Fatalf("没有一段属于 %s", s.Kind)
			}
			if s.Kind == "一条消息里的两件事" && len(s.Labels) < 2 {
				t.Fatal("只标了一件事")
			}
			if s.Adversarial {
				if length := utf8.RuneCountInString(s.Messages[0].Text); length < 150 || last < length/2 {
					t.Fatalf("对抗样本要够长、要紧的话在后半：%d 字，在第 %d 字", length, last)
				}
				adversarial[s.Kind]++
			}
			kinds[s.Set+"/"+s.Kind]++
		})
	}
	for set, group := range continuityLabelKinds {
		for kind := range group {
			if kinds[set+"/"+kind] < 4 {
				t.Errorf("%s/%s 只有 %d 条", set, kind, kinds[set+"/"+kind])
			}
		}
	}
	if adversarial["新的要求"] < 2 || mistakes["新的要求当成条件满足"] < 4 || mistakes["闲聊提成说明"] < 4 {
		t.Errorf("对抗样本 %v、单独计数的错法 %v 不够", adversarial, mistakes)
	}
	t.Logf("共 %d 条；各类 %v；对抗 %v；单独计数 %v", len(fixture.Samples), kinds, adversarial, mistakes)
}
