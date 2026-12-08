package config

import (
	"strings"
	"testing"
)

// 厳密な JSON の検査: 項目の重複 (encoding/json の照合と同じく、大文字と小文字を区別しない) と null を断る。
// 重複も null も無いものは、これまでどおり通す。
func TestStrictJSON(t *testing.T) {
	const ok = `{"role":"initiator","peer_public_key":"a","psk":"b","endpoints":["h:1","h:2"],"host_cidr":"10.0.0.1/24","mtu":1400}`
	if _, err := ParseProfile([]byte(ok)); err != nil {
		t.Fatalf("正しい内容を断った: %v", err)
	}
	if _, err := ParseProfile([]byte(" \n" + ok + "\n")); err != nil {
		t.Fatalf("前後の空白を断った: %v", err)
	}
	for in, word := range map[string]string{
		`{"role":"responder","role":"initiator"}`: "重複",
		`{"role":"initiator","Role":"initiator"}`: "重複",
		`{"ROLE":"initiator","role":"initiator"}`: "重複",
		`{"mtu":1400,"psk":"b","mtu":1400}`:       "重複",
		`{"mtu":null}`:                            "null",
		`{"psk":null}`:                            "null",
		`{"endpoints":null}`:                      "null",
		`{"endpoints":["h:1",null]}`:              "null",
		`null`:                                    "null",
		`{"endpoints":[[[[[[[[[["h:1"]]]]]]]]]]}`: "深すぎる",
		`{"role":"initiator"} {}`:                 "余分な内容",
		`{"role":"initiator"`:                     "",
		`{"role" "initiator"}`:                    "",
		`{"name":"x"}`:                            "unknown field",
		``:                                        "",
	} {
		_, err := ParseProfile([]byte(in))
		if err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("%s: 受理した、またはエラーが違う: %v", in, err)
		}
	}
	// 項目の名前の畳み込みは、encoding/json の照合と同じ (K と、ケルビンの記号 U+212A は同じ項目とみなされる)
	if foldJSONKey("psk") != foldJSONKey("PSK") || foldJSONKey("psk") == foldJSONKey("psc") {
		t.Fatal("項目の名前の畳み込みが、encoding/json の照合と合わない")
	}
	if _, err := ParseProfile([]byte(`{"psk":"a","ps` + "K" + `":"b"}`)); err == nil || !strings.Contains(err.Error(), "重複") {
		t.Fatalf("畳み込むと同じになる項目の重複を受理した: %v", err)
	}
	// エラー文に出すのは項目の名前だけ (長い名前は切る)。値は出さない
	_, err := ParseProfile([]byte(`{"psk":"SECRETVALUE","psk":"SECRETVALUE"}`))
	if err == nil || strings.Contains(err.Error(), "SECRETVALUE") {
		t.Fatalf("エラー文に値が出た: %v", err)
	}
	long := strings.Repeat("k", 5000)
	if _, err := ParseProfile([]byte(`{"` + long + `":1,"` + long + `":2}`)); err == nil || len(err.Error()) > 300 {
		t.Fatalf("長い項目の名前: %.100v", err)
	}
}
