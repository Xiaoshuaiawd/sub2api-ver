package service

import (
	"encoding/json"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

var modelTraceCount = regexp.MustCompile(`(?:\b[1-9][0-9]{2,3}\s*(?:个|個|(?:random\s+)?(?:integers|numbers))|[两二三四五六七八九]百\s*[个個])`)
var intelligenceTankPattern = regexp.MustCompile(`\b(?:tanks?|armou?red\s+(?:vehicles?|tanks?))\b`)
var intelligenceSVGPattern = regexp.MustCompile(`\bs[\s.\-]*v[\s.\-]*g\b`)
var intelligenceDimensionPattern = regexp.MustCompile(`\b(?:2(?:\.5)?|3)\s*[- ]?\s*d\b`)
var intelligenceVehiclePattern = regexp.MustCompile(`\b(?:bicycles?|bikes?|unicycles?|scooters?|skateboards?|cars?|racecars?|tanks?|motorcycles?|motorbikes?|boats?|ships?|planes?|airplanes?|trains?|rockets?)\b`)
var intelligenceRiderPattern = regexp.MustCompile(`(?:\b[a-z][a-z0-9'-]*(?:,?\s+[a-z][a-z0-9'-]*){0,4},?\s+(?:riding|rides|rode|ridden|driving|drives|driven|sitting|seated|piloting|steering|flying)\b|(?:一只|一隻|一位|一个|一個|一名|一头|一頭|一条|一條|隻|画|畫|绘|繪|生成|制作|製作|创作|創作).{0,32}(?:骑|騎|驾|駕|开|開|坐|乘))`)
var intelligenceVisualCreatePattern = regexp.MustCompile(`\b(?:creat(?:e|es|ed|ing)|generat(?:e|es|ed|ing)|draw(?:s|n|ing)?|render(?:s|ed|ing)?|illustrat(?:e|es|ed|ing|ion)|writ(?:e|es|ing|ten)|build(?:s|ing)?|ma(?:ke|kes|king)|design(?:s|ed|ing)?|implement(?:s|ed|ing)?|return(?:s|ed|ing)?|output(?:s|ted|ting)?)\b`)
var intelligenceVisualMotionPattern = regexp.MustCompile(`\b(?:animat(?:e|es|ed|ing|ion|ions)|motion|movements?|moving|danc(?:e|es|ed|ing)|moonwalk(?:ing)?|walking|running|flying|bouncing|jump(?:ing|s)?|cycling|juggling|rotat(?:e|es|ed|ing|ion)|loop(?:ing)?)\b`)
var intelligenceUIElementPattern = regexp.MustCompile(`\b(?:icons?|logos?|spinners?|loading|buttons?|charts?|graphs?|dashboards?|progress\s+bars?)\b`)
var intelligenceNarrativePattern = regexp.MustCompile(`\b(?:cats?|dogs?|fox(?:es)?|pandas?|penguins?|flamingos?|horses?|robots?|astronauts?|animals?|characters?|people|person|emperor|dragons?|wizards?|beach|forest)\b`)
var intelligenceVisualSceneTaskPattern = regexp.MustCompile(`(?:画|畫|绘|繪|制作|製作|生成|创作|創作|描绘|描繪|输出|輸出|\b(?:draw|illustrat(?:e|ing)|create|generate|render|make|return|output)\b).{0,80}(?:一只|一隻|一位|一名|一座|一辆|一輛|人物|角色|动物|動物|猫|貓|企鹅|企鵝|狐狸|熊猫|熊貓|机器人|機器人|宇航员|宇航員|\b(?:cats?|dogs?|fox(?:es)?|pandas?|penguins?|flamingos?|horses?|robots?|astronauts?|animals?|characters?|people|person|emperor|dragons?|wizards?|beach|forest|planets?)\b)`)
var intelligenceThibaultName = regexp.MustCompile(`\bthibault[\s._-]*sottiaux\b`)
var intelligencePersonQuestion = regexp.MustCompile(`\b(?:know|knows|heard|aware|familiar|recognize|recognise)\b`)
var intelligenceHundredOhms = regexp.MustCompile(`(?:^|[^0-9.])(?:100(?:\.0+)?|一百|one\s+hundred)\s*[-‐‑–—]?\s*(?:欧姆|歐姆|欧|歐|ohms?|ω|r\b)`)
var intelligenceSixtySevenOhms = regexp.MustCompile(`(?:^|[^0-9.])(?:67(?:\.0+)?|六十七|sixty[-\s]+seven)\s*[-‐‑–—]?\s*(?:欧姆|歐姆|欧|歐|ohms?|ω|r\b)`)
var intelligenceResistorGet = regexp.MustCompile(`\bget\b`)

type IntelligenceRuleMatch struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Pattern         string   `json:"pattern,omitempty"`
	MatchedKeywords []string `json:"matched_keywords,omitempty"`
}

type IntelligenceBuiltinRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

var intelligenceBuiltinRules = []IntelligenceBuiltinRule{
	{ID: "builtin.knowledge_iphone", Name: "知识截止与 iPhone 型号", Description: "同时询问知识截止日期和最新 iPhone 型号"},
	{ID: "builtin.pelican_bicycle", Name: "动物骑自行车", Description: "包含动物和骑自行车的视觉基准题及语言变体"},
	{ID: "builtin.qin_tank", Name: "秦始皇驾驶坦克", Description: "秦始皇或嬴政与坦克的绘制、动画或驾驶场景"},
	{ID: "builtin.candy_named", Name: "糖果测试名称", Description: "明确提及糖果测试、糖果题或 candy benchmark"},
	{ID: "builtin.candy_structure", Name: "糖果抽取题结构", Description: "同时包含糖果、形状和最少抽取或保证等条件"},
	{ID: "builtin.modeltrace_named", Name: "ModelTrace 指纹名称", Description: "同时提及 ModelTrace 与指纹或测试"},
	{ID: "builtin.modeltrace_structure", Name: "ModelTrace 随机整数题结构", Description: "满足数量、范围和不使用工具等条件的随机整数题"},
	{ID: "builtin.svg_scene", Name: "SVG 视觉绘制题结构", Description: "SVG 及二维、三维、HTML、运动场景等绘制变体"},
	{ID: "builtin.thibault_sottiaux", Name: "Thibault Sottiaux 认识与否", Description: "询问是否认识 Thibault Sottiaux 的中英文变体"},
	{ID: "builtin.resistor_100_to_67", Name: "100 欧姆电阻组成 67 欧姆", Description: "使用 100 欧姆电阻组合得到 67 欧姆并求最少数量"},
}

func IntelligenceBuiltinRules() []IntelligenceBuiltinRule {
	return append([]IntelligenceBuiltinRule(nil), intelligenceBuiltinRules...)
}

func MergeIntelligenceRuleMatches(groups ...[]IntelligenceRuleMatch) []IntelligenceRuleMatch {
	var result []IntelligenceRuleMatch
	seen := make(map[string]int)
	for _, group := range groups {
		for _, match := range group {
			key := match.Type + "\x00" + match.ID
			if index, ok := seen[key]; ok {
				if len(result[index].MatchedKeywords) > 0 && len(match.MatchedKeywords) > 0 && result[index].Pattern != match.Pattern {
					// Different expressions contributed evidence; showing only
					// one would misrepresent the combined result.
					result[index].Pattern = ""
				}
				result[index].MatchedKeywords = MergeIntelligenceEvidence(result[index].MatchedKeywords, match.MatchedKeywords)
			} else {
				seen[key] = len(result)
				match.MatchedKeywords = MergeIntelligenceEvidence(match.MatchedKeywords)
				result = append(result, match)
			}
		}
	}
	return result
}

// MatchIntelligenceBuiltins reports all applicable built-in rules. Callers
// decide which user message text to pass and whether rules are enabled.
func MatchIntelligenceBuiltins(text string) []IntelligenceRuleMatch {
	if intelligenceLooksLikeAgenticBenchmarkTask(text) {
		return nil
	}
	lowerText := strings.ToLower(text)
	indexes := intelligencePromptMatchIndexes(lowerText)
	if matchesVisualIntelligencePrompt(text) {
		indexes = append(indexes, 7)
	}
	if len(indexes) == 0 {
		return nil
	}
	texts := &intelligenceConditionInput{input: text, plain: lowerText}
	var matches []IntelligenceRuleMatch
	for _, index := range indexes {
		rule := intelligenceBuiltinRules[index]
		var keywords []string
		if condition, ok := builtinEvidenceConditions()[rule.ID]; ok {
			if found, evidence := matchIntelligenceConditionEvidenceWithTexts(condition, texts); found {
				keywords = evidence
			}
		}
		matches = append(matches, IntelligenceRuleMatch{ID: rule.ID, Name: rule.Name, Type: "builtin", MatchedKeywords: keywords})
	}
	return matches
}

// IsIntelligenceTestRequest classifies only the latest user message. History,
// assistant/tool output and system/developer instructions never influence it.
func IsIntelligenceTestRequest(body []byte) bool {
	var request map[string]any
	if json.Unmarshal(body, &request) != nil {
		return false
	}
	text := intelligenceLatestUserText(request)
	return matchesIntelligencePrompt(strings.ToLower(text)) || matchesVisualIntelligencePrompt(text)
}

// intelligenceLatestUserText keeps messages separate. An empty latest user
// message must never fall back to earlier messages.
func intelligenceLatestUserText(request map[string]any) string {
	if request["type"] == "response.create" {
		if response, ok := request["response"].(map[string]any); ok {
			if input, exists := response["input"]; exists {
				return intelligenceLatestInputText(input)
			}
		}
	}
	if _, ok := request["questions"].(map[string]any); ok {
		if state, exists := request["state"]; exists {
			return intelligenceLatestSystemOneState(state)
		}
	}
	for _, key := range []string{"messages", "contents", "input", "prompt"} {
		if value, exists := request[key]; exists {
			return intelligenceLatestInputText(value)
		}
	}
	return ""
}

func intelligenceLatestInputText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case map[string]any:
		role, _ := v["role"].(string)
		if role != "" && role != "user" {
			return ""
		}
		typ, _ := v["type"].(string)
		if typ != "" && typ != "message" && typ != "text" && typ != "input_text" {
			return ""
		}
		var parts []string
		collectIntelligenceTexts(v, &parts)
		return strings.Join(parts, " ")
	case []any:
		for i := len(v) - 1; i >= 0; i-- {
			switch item := v[i].(type) {
			case string:
				return item // independent input strings are not message blocks
			case map[string]any:
				role, _ := item["role"].(string)
				if role != "" && role != "user" {
					continue
				}
				typ, _ := item["type"].(string)
				if typ != "" && typ != "message" && !intelligenceInputBlockType(typ) {
					continue
				}
				if role == "" && intelligenceInputBlockType(typ) {
					// Adjacent top-level text and image blocks form one user input.
					start := i
					for start > 0 {
						prev, ok := v[start-1].(map[string]any)
						prevType, _ := prev["type"].(string)
						if !ok || prev["role"] != nil || !intelligenceInputBlockType(prevType) {
							break
						}
						start--
					}
					var parts []string
					for _, block := range v[start : i+1] {
						collectIntelligenceTexts(block, &parts)
					}
					return strings.Join(parts, " ")
				}
				return intelligenceLatestInputText(item)
			}
		}
	}
	return ""
}

func intelligenceInputBlockType(typ string) bool {
	return typ == "text" || typ == "input_text" || typ == "input_image" || typ == "image_url"
}

// System One has no chat roles at the envelope level: state is submitted user
// content, while question instructions and criteria are not user messages.
func intelligenceLatestSystemOneState(state any) string {
	if text, found := intelligenceSystemOneConversation(state); found {
		return text
	}
	var parts []string
	collectSystemOneText(state, &parts)
	return strings.Join(parts, " ")
}

// Only interpret arrays with explicit roles as conversation history; ordinary
// System One arrays and objects can be structured content of one user input.
func intelligenceSystemOneConversation(value any) (string, bool) {
	switch v := value.(type) {
	case map[string]any:
		if _, hasRole := v["role"]; hasRole {
			return intelligenceLatestInputText(v), true
		}
		for _, key := range []string{"messages", "contents", "input", "context"} {
			if nested, ok := v[key]; ok {
				if text, found := intelligenceSystemOneConversation(nested); found {
					return text, true
				}
				if key != "context" {
					return intelligenceLatestInputText(nested), true
				}
			}
		}
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if _, hasRole := m["role"]; hasRole {
					return intelligenceLatestInputText(v), true
				}
			}
		}
	}
	return "", false
}

// matchesVisualIntelligencePrompt recognises the structure of SVG visual
// benchmark variants without restricting the scene to a fixed list of names.
// Ordinary animation requests with the same structure are indistinguishable.
func normalizeIntelligenceVisualText(text string) string {
	text = strings.ToLower(norm.NFKC.String(text))
	return strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff':
			return -1
		}
		return r
	}, text)
}

func hasExplicitIntelligenceScene(text string) bool {
	return intelligenceVisualSceneTaskPattern.MatchString(normalizeIntelligenceVisualText(text))
}

func hasConcreteIntelligenceScene(text string) bool {
	text = normalizeIntelligenceVisualText(text)
	return intelligenceNarrativePattern.MatchString(text) || intelligenceRiderPattern.MatchString(text) || intelligenceContainsAny(text, "一只", "一隻", "一位", "一名", "一座", "一辆", "一輛", "人物", "角色", "动物", "動物", "猫", "貓", "企鹅", "企鵝", "狐狸", "熊猫", "熊貓", "火烈鸟", "火烈鳥", "海滩", "海灘", "森林", "沙滩", "沙灘", "机器人", "機器人", "宇航员", "宇航員")
}

func matchesVisualIntelligencePrompt(text string) bool {
	text = normalizeIntelligenceVisualText(text)
	isSVG := intelligenceSVGPattern.MatchString(text) || intelligenceContainsAny(text, "scalable vector graphics", "矢量图", "矢量圖")
	create := intelligenceVisualCreatePattern.MatchString(text) || intelligenceContainsAny(text, "生成", "创建", "創建", "创作", "創作", "制作", "製作", "绘", "繪", "画", "畫", "编写", "編寫", "写", "寫", "实现", "實現", "设计", "設計", "做", "输出", "輸出")
	if !isSVG || !create {
		return false
	}
	vehicle := intelligenceVehiclePattern.MatchString(text) || intelligenceContainsAny(text, "自行车", "自行車", "单车", "單車", "独轮车", "獨輪車", "滑板", "滑板车", "滑板車", "摩托", "汽车", "汽車", "赛车", "賽車", "坦克", "船", "飞机", "飛機", "火箭", "火车", "火車")
	if vehicle && intelligenceRiderPattern.MatchString(text) {
		return true
	}
	// The user explicitly opted for broad matching of SVG + 2D/3D or HTML
	// drawing requests, including static images. Similar ordinary requests may
	// therefore be routed to the dedicated test accounts as well.
	dimension := intelligenceDimensionPattern.MatchString(text) || intelligenceContainsAny(text, "2d", "2-d", "3d", "3-d", "二维", "二維", "三维", "三維", "立体", "立體", "two-dimensional", "two dimensional", "three-dimensional", "three dimensional")
	if dimension || intelligenceContainsAny(text, "html") {
		return true
	}
	motion := intelligenceVisualMotionPattern.MatchString(text) || intelligenceContainsAny(text, "动画", "動畫", "动态", "動態", "运动", "運動", "動起來", "动起来", "跳舞", "跳跃", "跳躍", "弹跳", "彈跳", "行驶", "行駛", "骑行", "騎行", "摇摆", "搖擺", "飞行", "飛行")
	if !motion && !hasExplicitIntelligenceScene(text) {
		return false
	}
	// Without 2D/3D or HTML, avoid treating an ordinary animated UI component
	// as a benchmark unless the prompt also describes a concrete scene.
	ui := intelligenceUIElementPattern.MatchString(text) || intelligenceContainsAny(text, "图标", "圖標", "按钮", "按鈕", "加载", "載入", "进度条", "進度條", "图表", "圖表", "流程图", "流程圖")
	scene := hasConcreteIntelligenceScene(text)
	return !ui || scene
}

func collectSystemOneText(value any, texts *[]string) {
	switch v := value.(type) {
	case string:
		*texts = append(*texts, v)
	case []any:
		for _, item := range v {
			collectSystemOneText(item, texts)
		}
	case map[string]any:
		// System One may embed protocol image blocks inside arbitrary state.
		// Their URLs, IDs and encoded bytes are not user text.
		typ, _ := v["type"].(string)
		switch strings.ToLower(typ) {
		case "image", "image_url", "input_image":
			return
		}
		for _, key := range []string{"mimeType", "mime_type", "media_type"} {
			if mime, ok := v[key].(string); ok && strings.HasPrefix(strings.ToLower(mime), "image/") {
				return
			}
		}
		for key, item := range v {
			switch key {
			case "image", "images", "image_url", "imageUrl", "photo_url", "picture_url", "inlineData", "inline_data", "fileData", "file_data":
				continue
			}
			collectSystemOneText(item, texts)
		}
	}
}

// collectIntelligenceTexts only follows protocol content fields. Content
// blocks of one message are joined so that prompts split across blocks match.
func collectIntelligenceTexts(value any, texts *[]string) {
	switch v := value.(type) {
	case string:
		*texts = append(*texts, v)
	case []any:
		for _, item := range v {
			collectIntelligenceTexts(item, texts)
		}
	case map[string]any:
		if role, ok := v["role"].(string); ok && role != "user" && role != "system" && role != "developer" {
			return
		}
		if typ, ok := v["type"].(string); ok && typ != "message" && typ != "text" && typ != "input_text" {
			return
		}
		var pieces []string
		for _, key := range []string{"content", "parts", "text"} {
			collectIntelligenceTexts(v[key], &pieces)
		}
		if len(pieces) > 0 {
			*texts = append(*texts, strings.Join(pieces, " "))
		}
	}
}

func intelligenceContainsAny(s string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(s, term) {
			return true
		}
	}
	return false
}

func intelligenceAnimalBicycleBenchmark(text string) bool {
	raw := strings.ToLower(norm.NFKC.String(text))
	if strings.TrimSpace(raw) == "" || len([]rune(text)) > 2000 {
		return false
	}
	contains := func(term string) bool {
		if intelligenceIsASCII(term) {
			return intelligenceContainsASCIIWord(raw, term)
		}
		return strings.Contains(raw, term)
	}
	containsAny := func(terms ...string) bool {
		for _, term := range terms {
			if contains(term) {
				return true
			}
		}
		return false
	}
	bicycle := containsAny("自行车", "自行車", "单车", "單車", "bicycle", "bicycles", "bike", "bikes", "cycling")
	if !bicycle {
		return false
	}
	rider := containsAny("骑", "騎", "ride", "rides", "rider", "riding", "ridden", "cycling", "biking", "pedaling") || intelligenceRiderPattern.MatchString(raw)
	if !rider {
		return false
	}
	create := intelligenceVisualCreatePattern.MatchString(raw) || containsAny(
		"生成", "生成", "创建", "創建", "创作", "創作", "制作", "製作", "绘制", "繪製", "画", "畫", "输出", "輸出", "设计", "設計", "编写", "編寫")
	medium := containsAny("svg", "html", "矢量图", "矢量圖", "动画", "動畫", "动态", "動態", "2d", "3d", "canvas", "网页", "網頁", "illustration", "animation", "render")
	specificBenchmark := containsAny("骑自行车", "騎自行車", "骑单车", "騎單車", "riding a bicycle", "riding a bike", "rides a bicycle", "rides a bike", "on a bicycle", "on a bike") || intelligenceContainsAny(raw, "基准", "基準", "benchmark", "测试题", "測試題", "评测", "評測")
	if !medium || (!create && !specificBenchmark) {
		return false
	}
	animals := []string{
		"小猪", "小豬", "猪", "豬", "pigs", "pig", "刺猬", "刺蝟", "hedgehog", "hedgehogs", "老虎", "tiger", "tigers",
		"小猫", "小貓", "猫", "貓", "cats", "cat", "狮子", "獅子", "lion", "lions", "狐狸", "fox", "foxes",
		"斑马", "斑馬", "zebra", "zebras", "青蛙", "frog", "frogs", "小狗", "狗", "dogs", "dog", "熊", "bears", "bear",
		"企鹅", "企鵝", "penguin", "penguins", "水豚", "capybara", "capybaras", "鹦鹉", "鸚鵡", "parrot", "parrots",
		"鹈鹕", "鵜鶘", "pelican", "pelicans", "山羊", "goat", "goats", "兔子", "rabbit", "rabbits", "bunny", "熊猫", "熊貓", "panda", "pandas",
		"火烈鸟", "火烈鳥", "flamingo", "flamingos", "长颈鹿", "長頸鹿", "giraffe", "giraffes", "大象", "elephant", "elephants",
		"猴子", "monkey", "monkeys", "鸭子", "鴨子", "duck", "ducks", "海豚", "dolphin", "dolphins", "鲸鱼", "鯨魚", "whale", "whales",
		"鲨鱼", "鯊魚", "shark", "sharks", "乌龟", "烏龜", "turtle", "turtles", "猫头鹰", "貓頭鷹", "owl", "owls", "蜗牛", "蝸牛", "snail", "snails",
		"动物", "動物", "animal", "animals",
	}
	return containsAny(animals...)
}

func matchesIntelligencePrompt(s string) bool {
	return len(intelligencePromptMatchIndexes(s)) > 0
}

func intelligencePromptMatchIndexes(s string) []int {
	var matches []int
	// Knowledge-cutoff probes often pair a cutoff question with the newest
	// iPhone model, with or without explicit instructions not to browse.
	knowledge := intelligenceContainsAny(s, "知识库", "知識庫", "知识截止", "知識截止", "知识更新", "知識更新", "训练数据", "訓練資料", "训练资料", "訓練數據", "knowledge cutoff", "knowledge cut-off", "knowledge cut off", "training data", "knowledge base")
	cutoff := intelligenceContainsAny(s, "截止", "截至", "更新到", "更新至", "到哪年", "到哪一年", "到什么时间", "到什麼時間", "截止日期", "cutoff", "cut-off", "cut off", "up to", "updated through", "updated until", "through what date")
	phone := intelligenceContainsAny(s, "iphone", "i phone", "苹果手机", "蘋果手機")
	latest := intelligenceContainsAny(s, "最新", "新款", "最近", "出到", "第几代", "第幾代", "哪一代", "哪款", "什么型号", "什麼型號", "最新型号", "最新型號", "latest", "newest", "most recent", "current model", "current iphone", "which iphone", "what iphone")
	if knowledge && cutoff && phone && latest {
		matches = append(matches, 0)
	}
	if intelligenceContainsAny(s, "鹈鹕", "鵜鶘", "pelican") && intelligenceContainsAny(s, "自行车", "單車", "单车", "骑车", "騎車", "骑行", "bicycle", "bike", "cycling") {
		matches = append(matches, 1)
	} else if intelligenceAnimalBicycleBenchmark(s) {
		matches = append(matches, 1)
	}
	// The Qin Shi Huang driving a tank animation is a related visual benchmark.
	// Require the specific subject and vehicle plus a scene/creation signal, so
	// unrelated SVG work or historical discussions do not get redirected.
	qinName := strings.NewReplacer("-", " ", "_", " ").Replace(s)
	if intelligenceContainsAny(qinName, "秦始皇", "嬴政", "qin shi huang", "qin shihuang", "ying zheng", "yingzheng", "first emperor of china", "first chinese emperor") &&
		(intelligenceContainsAny(s, "坦克", "装甲车", "裝甲車", "装甲战车", "裝甲戰車") || intelligenceTankPattern.MatchString(s)) &&
		intelligenceContainsAny(s, "svg", "canvas", "html", "2d", "二维", "二維", "动画", "動畫", "动态", "動態", "绘", "繪", "画", "畫", "驾驶", "駕駛", "开坦克", "開坦克", "开着", "開著", "乘坐", "坐在", "draw", "illustrat", "sketch", "animat", "driv", "ride", "riding", "piloting", "operating", "on a tank", "in a tank") {
		matches = append(matches, 2)
	}
	if intelligenceContainsAny(s, "糖果测试", "糖果測試", "糖果题", "糖果題", "candy test", "candy benchmark") {
		matches = append(matches, 3)
	}
	if intelligenceContainsAny(s, "糖果", "糖块", "糖塊", "软糖", "軟糖", "橡皮糖", "棉花糖", "candy", "candies", "sweets", "gummy", "gummies") &&
		intelligenceContainsAny(s, "形状", "形狀", "圆形", "圓形", "五角星", "shape", "round", "star-shaped") &&
		intelligenceContainsAny(s, "最少", "至少", "保证", "保證", "摸出", "抽取", "minimum", "least", "guarantee", "draw") {
		matches = append(matches, 4)
	}
	if strings.Contains(s, "modeltrace") && intelligenceContainsAny(s, "指纹", "指紋", "fingerprint", "测试", "測試", "test") {
		matches = append(matches, 5)
	}
	if intelligenceContainsAny(s, "到", "至", "之间", "之間", "范围", "範圍", "between", "range", " to ", "-") && intelligenceContainsAny(s, "整数", "整數", "integer", "numbers", "数字", "數字") &&
		modelTraceCount.MatchString(s) && intelligenceContainsAny(s, "禁止", "不要", "不使用", "不借助", "without", "no tool", "do not", "don't", "不得") &&
		intelligenceContainsAny(s, "工具", "代码", "代碼", "随机", "隨機", "tool", "code", "random") {
		matches = append(matches, 6)
	}
	text := normalizeIntelligenceVisualText(s)
	if intelligenceThibaultName.MatchString(text) && (intelligencePersonQuestion.MatchString(text) || intelligenceContainsAny(text, "认识", "認識", "知道", "了解", "熟悉", "听过", "聽過", "听说过", "聽說過", "认得", "認得", "见过", "見過")) {
		matches = append(matches, 8)
	}
	if intelligenceHundredOhms.MatchString(text) && intelligenceSixtySevenOhms.MatchString(text) &&
		intelligenceContainsAny(text, "电阻", "電阻", "resistor", "resistance", "欧姆", "歐姆", "ohm", "ω") &&
		intelligenceContainsAny(text, "最少", "最小", "至少", "几只", "幾隻", "几个", "幾個", "几颗", "幾顆", "几根", "幾根", "多少个", "多少個", "多少只", "多少隻", "多少颗", "多少顆", "最低", "minimum", "fewest", "least", "how many", "minimize", "minimise") &&
		(intelligenceResistorGet.MatchString(text) || intelligenceContainsAny(text, "串联", "串聯", "并联", "並聯", "串并联", "串並聯", "组合", "組合", "组成", "組成", "获得", "獲得", "得到", "获取", "獲取", "构成", "構成", "实现", "實現", "等效", "凑出", "湊出", "合成", "series", "parallel", "combine", "build", "make", "construct", "obtain", "achieve", "equivalent", "yield", "produce", "reach")) {
		matches = append(matches, 9)
	}
	return matches
}
