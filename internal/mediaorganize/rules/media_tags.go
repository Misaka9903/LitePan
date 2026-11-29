package rules

import (
	"fmt"
	"regexp"
	"strings"
)

var qualityTokenRe = regexp.MustCompile(`(?i)(?:4320[pP]|2160[pP]|1080[pP]|720[pP]|480[pP]|4[Kk]|2[Kk]|8[Kk]|UHD|FHD|FullHD|WEB[-. ]?DL|WEB[-. ]?Rip|BluRay|BDRip|BDMV|BD25|BD50|HDTV|HDTVrip|DVDRip|DVD[-. ]?9|DVD[-. ]?5|REMUX|Repack|Proper|Extended|Director'?s[. ]Cut|Theatrical|Uncut|HDR10\+?|HDR|Dolby[. ]Vision|DoVi|DV\b|SDR|HLG|1[02][-. ]?bit|8[-. ]?bit|\bVC[-.]?1\b|\bMPEG[-.]?2\b|H[-.]?264|H[-.]?265|HEVC|AVC|x264|x265|VP9|AV1|DTS[-.]?HD[. ]?MA|DTS[-.]?HD[. ]?HRA|DTS[-.]?HD|DTS[-.:]?X|DTS|DDP|DD\+|DD|AC3|EAC3|TrueHD|Atmos|FLAC|AAC|OPUS|MP3|PCM|\d{1,3}(?:\.\d+)?[-. ]?fps|MultiAudio|Multi[. ]?Lang)`)

var (
	combinedAACChannelsRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])AAC(\d\.\d)(?:$|[^A-Za-z0-9])`)
	combinedPCMChannelsRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])PCM(\d\.\d)(?:$|[^A-Za-z0-9])`)
	combinedDDChannelsRe  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])DD\+?(\d\.\d)(?:$|[^A-Za-z0-9])`)
	combinedAC3ChannelsRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])AC3[-.]?(\d\.\d)(?:$|[^A-Za-z0-9])`)
	dtsXPatternRe         = regexp.MustCompile(`(?i)DTS[-.:]?X`)
	dtsHDMAPatternRe      = regexp.MustCompile(`(?i)DTS[-.]?HD[-.]?MA`)
	dtsHDHRAPatternRe     = regexp.MustCompile(`(?i)DTS[-.]?HD[-.]?HRA`)
	dolbyTrueHDPatternRe  = regexp.MustCompile(`(?i)(?:Dolby[-.]?)?TrueHD`)
	channelLayoutRe       = regexp.MustCompile(`(?:^|[^0-9])([157]\.[01]|2\.0|2\.1|6\.1|1\.0)(?:$|[^0-9])`)
	frameRateTokenRe      = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{2,3}(?:\.\d+)?)\s*fps(?:$|[^0-9])`)
	bracketInnerRe        = regexp.MustCompile(`\[([^\]]+)\]|【([^】]+)】`)
)

var validChannelLayouts = map[string]struct{}{
	"1.0": {}, "2.0": {}, "2.1": {}, "4.0": {}, "5.0": {}, "5.1": {}, "6.1": {}, "7.0": {}, "7.1": {},
}

// normalizeChannelLayout 只保留标准声道布局，其它一律视为「没解析到」。
// go-fish 对 "VC-1.8-bit" 这类相邻标签会吐出 1.8，必须在入口挡掉。
func normalizeChannelLayout(value string) string {
	v := strings.TrimSpace(value)
	if _, ok := validChannelLayouts[v]; !ok {
		return ""
	}
	return v
}

func EnrichMediaTagsFromFilename(name string, m map[string]any) {
	if m == nil {
		return
	}
	stem, _ := splitStemExt(strings.TrimSpace(name))
	if stem == "" {
		return
	}
	scanned := scanMediaTagsFromStem(stem)
	mergeScannedScreenSize(m, scanned.screenSize)
	mergeScannedString(m, "hdr", scanned.hdr)
	mergeScannedString(m, "bit_depth", scanned.bitDepth)
	mergeScannedString(m, "frame_rate", scanned.frameRate)
	mergeScannedString(m, "video_codec", scanned.videoCodec)
	mergeScannedAudioCodec(m, scanned.audioCodec)
	mergeScannedString(m, "audio_channels", scanned.audioChannels)
}

func mergeScannedScreenSize(m map[string]any, scanned string) {
	if scanned == "" {
		return
	}
	if mediaTagEmpty(m, "screen_size") {
		m["screen_size"] = scanned
		return
	}
	old := strings.ToLower(fmt.Sprint(m["screen_size"]))
	if screenSizeRank(scanned) > screenSizeRank(old) {
		m["screen_size"] = scanned
	}
}

func mergeScannedString(m map[string]any, key, scanned string) {
	if scanned == "" {
		return
	}
	if mediaTagEmpty(m, key) {
		m[key] = scanned
	}
}

func mergeScannedAudioCodec(m map[string]any, scanned string) {
	if scanned == "" {
		return
	}
	if mediaTagEmpty(m, "audio_codec") {
		m["audio_codec"] = scanned
		return
	}
	old := fmt.Sprint(m["audio_codec"])
	if audioCodecRank(scanned) > audioCodecRank(old) {
		m["audio_codec"] = scanned
	}
}

func audioCodecRank(codec string) int {
	_, rank := classifyAudioCodecToken(strings.TrimSpace(codec))
	if rank > 0 {
		return rank
	}
	// 分类器会把连字符归一成空格，匹配不到 "DTS-HD" 这类写法，这里补上。
	switch strings.ToUpper(strings.TrimSpace(codec)) {
	case "DTS-X":
		return 75
	case "DTS-HD MA":
		return 90
	case "DTS-HD HRA":
		return 85
	case "DTS-HD":
		return 80
	default:
		return 10
	}
}

func enrichParsedMediaTags(name string, p ParsedMedia) ParsedMedia {
	m := p.ToMap()
	EnrichMediaTagsFromFilename(name, m)
	return parsedFromMap(m)
}

// mediaTagProbeKeys 是「探测真实文件头」可以提供的标签键。
var mediaTagProbeKeys = map[string]struct{}{
	"screen_size": {}, "hdr": {}, "bit_depth": {}, "frame_rate": {},
	"video_codec": {}, "audio_codec": {}, "audio_channels": {},
}

// MergeProbedTags 把探测到的标签合并进文件名解析结果。
// 以探测值为准；探测不到的字段保留原值（来源、版本这类信息不在容器元数据里）。
func MergeProbedTags(p ParsedMedia, probed map[string]string) ParsedMedia {
	if len(probed) == 0 {
		return p
	}
	m := p.ToMap()
	for key, value := range probed {
		if _, ok := mediaTagProbeKeys[key]; !ok {
			continue
		}
		v := strings.TrimSpace(value)
		if v == "" {
			continue
		}
		m[key] = v
	}
	return parsedFromMap(m)
}

func mediaTagEmpty(m map[string]any, key string) bool {
	if m == nil {
		return true
	}
	v, ok := m[key]
	if !ok || v == nil {
		return true
	}
	return strings.TrimSpace(fmt.Sprint(v)) == ""
}

type mediaTagScanResult struct {
	screenSize    string
	hdr           string
	bitDepth      string
	frameRate     string
	videoCodec    string
	audioCodec    string
	audioChannels string
}

func scanMediaTagsFromStem(stem string) mediaTagScanResult {
	out := mediaTagScanResult{}
	scanText := expandStemForTagScan(stem)

	applyCombinedPatterns(scanText, &out)

	screenRank := -1
	audioRank := -1
	for _, token := range qualityTokenRe.FindAllString(scanText, -1) {
		field, value, rank := classifyQualityToken(token)
		if field == "" || value == "" {
			continue
		}
		switch field {
		case "screen_size":
			if rank > screenRank {
				screenRank = rank
				out.screenSize = value
			}
		case "hdr":
			if out.hdr == "" {
				out.hdr = value
			}
		case "bit_depth":
			if out.bitDepth == "" {
				out.bitDepth = value
			}
		case "frame_rate":
			if out.frameRate == "" {
				out.frameRate = value
			}
		case "video_codec":
			if out.videoCodec == "" {
				out.videoCodec = value
			}
		case "audio_codec":
			if rank > audioRank {
				audioRank = rank
				out.audioCodec = value
			}
		case "audio_channels":
			if out.audioChannels == "" {
				out.audioChannels = value
			}
		}
	}
	return out
}

func expandStemForTagScan(stem string) string {
	var b strings.Builder
	b.WriteString(stem)
	b.WriteByte(' ')
	for _, inner := range bracketInners(stem) {
		b.WriteString(strings.TrimSpace(inner))
		b.WriteByte(' ')
	}
	return b.String()
}

func applyCombinedPatterns(text string, out *mediaTagScanResult) {
	if m := combinedAACChannelsRe.FindStringSubmatch(text); len(m) >= 2 {
		out.audioCodec = "AAC"
		out.audioChannels = m[1]
	}
	if m := combinedPCMChannelsRe.FindStringSubmatch(text); len(m) >= 2 {
		out.audioCodec = "PCM"
		out.audioChannels = m[1]
	}
	if m := combinedDDChannelsRe.FindStringSubmatch(text); len(m) >= 2 {
		if out.audioCodec == "" {
			out.audioCodec = "DDP"
		}
		if out.audioChannels == "" {
			out.audioChannels = m[1]
		}
	}
	if m := combinedAC3ChannelsRe.FindStringSubmatch(text); len(m) >= 2 {
		if out.audioCodec == "" {
			out.audioCodec = "DD"
		}
		if out.audioChannels == "" {
			out.audioChannels = m[1]
		}
	}
	if dtsXPatternRe.MatchString(text) {
		out.audioCodec = "DTS:X"
	} else if dtsHDMAPatternRe.MatchString(text) && out.audioCodec == "" {
		out.audioCodec = "DTS-HD MA"
	}
	if dtsHDHRAPatternRe.MatchString(text) && out.audioCodec == "" {
		out.audioCodec = "DTS-HD HRA"
	}
	if dolbyTrueHDPatternRe.MatchString(text) && out.audioCodec == "" {
		out.audioCodec = "TrueHD"
	}
	if out.audioChannels == "" {
		if m := channelLayoutRe.FindStringSubmatch(text); len(m) >= 2 {
			out.audioChannels = m[1]
		}
	}
}

func classifyQualityToken(raw string) (field, value string, rank int) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", "", 0
	}

	if m := frameRateTokenRe.FindStringSubmatch(" " + token + " "); len(m) >= 2 {
		return "frame_rate", normalizeFrameRate(m[1]), 0
	}
	if strings.HasSuffix(strings.ToLower(token), "fps") {
		return "frame_rate", normalizeFrameRate(strings.TrimSuffix(strings.ToLower(token), "fps")), 0
	}

	if size, r := classifyScreenSizeToken(token); size != "" {
		return "screen_size", size, r
	}
	if hdr := classifyHDRToken(token); hdr != "" {
		return "hdr", hdr, 0
	}
	if bd := classifyBitDepthToken(token); bd != "" {
		return "bit_depth", bd, 0
	}
	if ch := classifyChannelToken(token); ch != "" {
		return "audio_channels", ch, 0
	}
	if vc := classifyVideoCodecToken(token); vc != "" {
		return "video_codec", vc, 0
	}
	if ac, pr := classifyAudioCodecToken(token); ac != "" {
		return "audio_codec", ac, pr
	}
	return "", "", 0
}

// screenSizeTokenRe 匹配分辨率 token（如 1080p / 2160P）。
var screenSizeTokenRe = regexp.MustCompile(`(?i)^(4320|2160|1080|720|480)[pP]$`)

func classifyScreenSizeToken(token string) (string, int) {
	switch strings.ToUpper(strings.TrimSpace(token)) {
	case "8K":
		return "4320p", 5
	case "4K", "UHD":
		return "2160p", 4
	case "2K":
		return "1080p", 3
	case "FHD", "FULLHD":
		return "1080p", 3
	}
	m := screenSizeTokenRe.FindStringSubmatch(token)
	if len(m) >= 2 {
		size := strings.ToLower(m[1]) + "p"
		return size, screenSizeRank(size)
	}
	return "", 0
}

func classifyChannelToken(token string) string {
	if m := regexp.MustCompile(`^(\d\.\d)$`).FindStringSubmatch(strings.TrimSpace(token)); len(m) >= 2 {
		if _, ok := validChannelLayouts[m[1]]; ok {
			return m[1]
		}
	}
	return ""
}

func classifyVideoCodecToken(token string) string {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "h.264", "h264", "h-264", "x264", "avc":
		return "H.264"
	case "h.265", "h265", "h-265", "x265", "hevc":
		return "H.265"
	case "av1":
		return "AV1"
	case "vp9":
		return "VP9"
	case "vc-1", "vc1":
		return "VC-1"
	case "mpeg-2", "mpeg2":
		return "MPEG-2"
	default:
		return ""
	}
}

func classifyAudioCodecToken(token string) (string, int) {
	norm := strings.ToLower(strings.TrimSpace(token))
	// 保留连字符：DTS-HD / DTS-HD MA / DTS:X 靠连字符区分，拆成空格会全部匹配不到。
	norm = regexp.MustCompile(`[\s._]+`).ReplaceAllString(norm, " ")
	switch {
	case strings.Contains(norm, "dts-x"), norm == "dts:x":
		return "DTS:X", 75
	case strings.Contains(norm, "dts-hd ma"), norm == "dtshdma":
		return "DTS-HD MA", 90
	case strings.Contains(norm, "dts-hd hra"):
		return "DTS-HD HRA", 85
	case strings.Contains(norm, "dts-hd"):
		return "DTS-HD", 80
	case norm == "dts":
		return "DTS", 70
	case norm == "ddp", norm == "dd+", strings.Contains(norm, "eac3"):
		return "DDP", 60
	case norm == "dd", norm == "ac3":
		return "DD", 55
	case strings.Contains(norm, "truehd"):
		return "TrueHD", 100
	case norm == "flac":
		return "FLAC", 50
	case norm == "aac":
		return "AAC", 40
	case norm == "pcm":
		return "PCM", 30
	case norm == "opus":
		return "Opus", 25
	case norm == "mp3":
		return "MP3", 20
	case norm == "atmos", strings.Contains(norm, "dolby atmos"):
		return "", 0
	default:
		return "", 0
	}
}

func bracketInners(stem string) []string {
	out := make([]string, 0)
	for _, m := range bracketInnerRe.FindAllStringSubmatch(stem, -1) {
		if len(m) >= 2 && strings.TrimSpace(m[1]) != "" {
			out = append(out, m[1])
		}
		if len(m) >= 3 && strings.TrimSpace(m[2]) != "" {
			out = append(out, m[2])
		}
	}
	return out
}

func screenSizeRank(token string) int {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "4320p", "8k":
		return 5
	case "2160p", "4k", "uhd":
		return 4
	case "1080p", "fhd", "2k":
		return 3
	case "720p":
		return 2
	case "480p":
		return 1
	default:
		return 0
	}
}

// classifyHDRToken 识别文件名里的动态范围标记。
func classifyHDRToken(raw string) string {
	t := strings.ToLower(strings.NewReplacer(".", "", "_", "", "-", "", " ", "").Replace(strings.TrimSpace(raw)))
	switch t {
	case "dovi", "dolbyvision", "dv":
		return "DoVi"
	case "hdr10+", "hdr10plus", "hdr10p":
		return "HDR10+"
	case "hdr10", "hdr":
		return "HDR10"
	case "hlg":
		return "HLG"
	case "sdr":
		return "SDR"
	}
	return ""
}

// classifyBitDepthToken 识别文件名里的色深标记。
func classifyBitDepthToken(raw string) string {
	t := strings.ToLower(strings.NewReplacer(".", "", "_", "", "-", "", " ", "").Replace(strings.TrimSpace(raw)))
	switch t {
	case "10bit", "10bits", "hi10p":
		return "10-bit"
	case "12bit", "12bits":
		return "12-bit"
	case "8bit", "8bits":
		return "8-bit"
	}
	return ""
}
