package feed

import (
	"regexp"
	"strconv"
	"strings"
)

type location struct{ region, city string }

var places = []struct {
	location
	labels string
}{
	{location{"美国", "凤凰城"}, "凤凰城 鳳凰城 菲尼克斯 phoenix phx"},
	{location{"美国", "洛杉矶"}, "洛杉矶 洛杉磯 losangeles lax"},
	{location{"美国", "圣何塞"}, "圣何塞 聖荷西 圣荷西 sanjose sjc"},
	{location{"美国", "西雅图"}, "西雅图 西雅圖 seattle sea"},
	{location{"美国", "纽约"}, "纽约 紐約 newyork nyc"},
	{location{"美国", "旧金山"}, "旧金山 舊金山 三藩市 sanfrancisco sfo"},
	{location{"美国", "达拉斯"}, "达拉斯 dallas dfw"},
	{location{"美国", "拉斯维加斯"}, "拉斯维加斯 lasvegas"},
	{location{"日本", "东京"}, "东京 東京 tokyo tyo nrt"},
	{location{"日本", "大阪"}, "大阪 osaka kix"},
	{location{"日本", "名古屋"}, "名古屋 nagoya"},
	{location{"韩国", "首尔"}, "首尔 首爾 seoul icn"},
	{location{"德国", "法兰克福"}, "法兰克福 法蘭克福 frankfurt"},
	{location{"英国", "伦敦"}, "伦敦 倫敦 london lhr"},
	{location{"法国", "巴黎"}, "巴黎 paris"},
	{location{"加拿大", "温哥华"}, "温哥华 vancouver"},
	{location{"加拿大", "多伦多"}, "多伦多 toronto"},
	{location{"澳大利亚", "悉尼"}, "悉尼 雪梨 sydney"},
	{location{"台湾", "台北"}, "台北 臺北 taipei"},
	{location{"香港", "香港"}, "香港 🇭🇰 hongkong hk hkg 港区"},
	{location{"新加坡", "新加坡"}, "新加坡 狮城 獅城 新国 🇸🇬 singapore sg sin sgp"},
	{location{"日本", ""}, "日本 🇯🇵 japan jp jpn"},
	{location{"美国", ""}, "美国 美國 美区 🇺🇸 unitedstates america us usa"},
	{location{"台湾", ""}, "台湾 臺灣 台灣 🇹🇼 taiwan tw twn"},
	{location{"韩国", ""}, "韩国 韓國 🇰🇷 southkorea korea kr kor"},
	{location{"澳门", ""}, "澳门 澳門 🇲🇴 macau macao mo"},
	{location{"德国", ""}, "德国 德國 🇩🇪 germany de deu"},
	{location{"加拿大", ""}, "加拿大 🇨🇦 canada ca can"},
	{location{"英国", ""}, "英国 英國 🇬🇧 unitedkingdom england uk gb gbr"},
	{location{"澳大利亚", ""}, "澳大利亚 澳大利亞 澳洲 🇦🇺 australia au aus"},
	{location{"法国", ""}, "法国 法國 🇫🇷 france fr fra"},
	{location{"马来西亚", ""}, "马来西亚 馬來西亞 吉隆坡 🇲🇾 malaysia my"},
	{location{"菲律宾", ""}, "菲律宾 菲律賓 马尼拉 🇵🇭 philippines ph"},
	{location{"泰国", ""}, "泰国 泰國 曼谷 🇹🇭 thailand bangkok th"},
	{location{"印度尼西亚", ""}, "印度尼西亚 印尼 雅加达 🇮🇩 indonesia jakarta id"},
	{location{"印度", ""}, "印度 🇮🇳 india ind"},
	{location{"荷兰", ""}, "荷兰 荷蘭 阿姆斯特丹 🇳🇱 netherlands amsterdam nl"},
	{location{"土耳其", ""}, "土耳其 伊斯坦布尔 🇹🇷 turkey tr"},
	{location{"俄罗斯", ""}, "俄罗斯 俄羅斯 莫斯科 🇷🇺 russia moscow ru"},
	{location{"越南", ""}, "越南 🇻🇳 vietnam vn"},
	{location{"巴西", ""}, "巴西 🇧🇷 brazil br"},
	{location{"阿联酋", ""}, "阿联酋 迪拜 🇦🇪 dubai uae"},
	{location{"瑞士", ""}, "瑞士 🇨🇭 switzerland ch"},
	{location{"意大利", ""}, "意大利 義大利 🇮🇹 italy it"},
	{location{"西班牙", ""}, "西班牙 🇪🇸 spain es"},
	{location{"中国大陆", ""}, "中国大陆 中國大陸 🇨🇳 china cn"},
}

var (
	ratePattern   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9.])(?:倍率|[x×])\s*[:=：]?\s*([0-9]{1,3}(?:\.[0-9]{1,3})?)|(?:^|[^0-9.])([0-9]{1,3}(?:\.[0-9]{1,3})?)\s*(?:倍|[x×](?:$|[^a-z0-9]))`)
	noticePattern = regexp.MustCompile(`(?i)(剩余流量|剩餘流量|流量剩余|流量重置|距离下次|套餐到期|到期时间|到期時間|官网地址|官方地址|订阅过期|訂閱過期|更新订阅|请勿使用|已用流量|traffic left|traffic remaining|expire[s]?[:： ])`)
)

func isNotice(name string) bool { return noticePattern.MatchString(name) }

func sensitiveName(name string, raw map[string]any) bool {
	if strings.ContainsAny(name, "<>") || strings.Contains(name, "://") {
		return true
	}
	for _, k := range []string{"password", "uuid", "token", "obfs-password"} {
		if secret := str(raw, k); secret != "" && (name == secret || len(secret) >= 6 && strings.Contains(name, secret)) {
			return true
		}
	}
	if strings.Contains(name, "=") {
		lower := strings.ToLower(name)
		for _, s := range []string{"token=", "password=", "secret=", "key=", "auth="} {
			if strings.Contains(lower, s) {
				return true
			}
		}
	}
	return false
}

// Split aliases once. Latin labels must match complete words, so "business"
// cannot be mistaken for US. City aliases take precedence over region codes.
var latin = make(map[string]int)

type aliasEntry struct {
	label string
	index int
}

var native []aliasEntry

func init() {
	for i, place := range places {
		for _, alias := range strings.Fields(place.labels) {
			if alias[0] < 128 {
				latin[alias] = i
			} else {
				native = append(native, aliasEntry{alias, i})
			}
		}
	}
}

func classify(name string) (string, string, float64) {
	var rate float64
	if strings.ContainsAny(name, "xX×倍") {
		if match := ratePattern.FindStringSubmatch(name); len(match) > 0 {
			rate, _ = strconv.ParseFloat(match[1]+match[2], 64)
		}
	}
	name = strings.ToLower(name)
	best := len(places)
	last := ""
	for word := range strings.FieldsFuncSeq(name, func(r rune) bool { return r < 'a' || r > 'z' }) {
		if i, ok := latin[word]; ok && i < best {
			best = i
		}
		if last != "" {
			if i, ok := latin[last+word]; ok && i < best {
				best = i
			}
		}
		last = word
	}
	for _, a := range native {
		if a.index >= best {
			break
		}
		if strings.Contains(name, a.label) {
			best = a.index
			break
		}
	}
	if best < len(places) {
		p := places[best]
		return p.region, p.city, rate
	}
	return "", "", rate
}
