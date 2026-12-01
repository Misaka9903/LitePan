package rules

import "testing"

func TestExtractEditionLabel(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"教父3 - The Godfather Part III (1990) PARTIII [2160p H.265 TrueHD 5.1]（柯达剪辑版）.mkv", "柯达剪辑版"},
		{"误杀 加长版.mkv", "加长版"},
		{"银翼杀手 导演剪辑版.mkv", "导演剪辑版"},
		{"银翼杀手 导演剪辑.mkv", "导演剪辑"},
		{"某电影.4K修复版.mkv", "4K修复版"},
		{"某电影.未删减版.mkv", "未删减版"},
		{"某电影（最终版）.mkv", "最终版"},
		{"某电影.特别加长版.mkv", "特别加长版"},
		// 不是版本标注
		{"天空之城 剧场版.mkv", ""},
		{"复仇者联盟4.mkv", ""},
		{"某电影 加长版预告.mkv", ""},
		{"The.Matrix.1999.mkv", ""},
	}
	for _, c := range cases {
		if got := ExtractEditionLabel(c.name); got != c.want {
			t.Errorf("ExtractEditionLabel(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}
