package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"lovyanvpn/internal/config"
)

// 鍵を扱うコマンドは、秘密鍵と事前共有鍵の値を画面にも記録にも出さない。出すのは公開鍵だけ。

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdKeygen(args []string) int {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	role := fs.String("role", "", "この端末の役割: initiator (接続を始める側) / responder (待ち受ける側)")
	psk := fs.Bool("psk", false, "事前共有鍵も作る (2 台のうち片方だけで指定し、できた psk.key をもう片方へ写す)")
	fs.Parse(args)
	res, err := config.Keygen(*dir, *role, *psk)
	if err != nil {
		fmt.Fprintf(os.Stderr, "keygen: %v\n", err)
		return 1
	}
	say := func(isNew bool, what string) {
		if isNew {
			fmt.Printf("作成: %s\n", what)
		} else {
			fmt.Printf("既存: %s (上書きしない)\n", what)
		}
	}
	fmt.Printf("設定ディレクトリ: %s\n", *dir)
	say(res.NewKey, config.PrivateKeyName+" (秘密鍵。この端末の外へ出さない)")
	say(res.NewConfig, config.ConfigName)
	switch {
	case res.NewPSK:
		fmt.Printf("作成: %s (事前共有鍵。もう片方の端末の設定ディレクトリへ、権限 600 のまま写す)\n", config.PSKName)
	case res.PSKPresent:
		fmt.Printf("既存: %s\n", config.PSKName)
	default:
		fmt.Printf("未設定: %s (もう片方の端末で keygen -psk で作ったものを、ここへ写す)\n", config.PSKName)
	}
	fmt.Printf("この端末の公開鍵 (相手の端末で setpeer -pub に渡す):\n%s\n", res.PublicKey)
	return 0
}

func cmdSetPeer(args []string) int {
	fs := flag.NewFlagSet("setpeer", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	pub := fs.String("pub", "", "相手の端末の公開鍵 (base64)")
	var eps multiFlag
	fs.Var(&eps, "endpoint", "initiator のみ: 相手の宛先候補 名前またはアドレス:ポート (複数指定可。指定すると置き換える)")
	fs.Parse(args)
	if *pub == "" && len(eps) == 0 {
		fmt.Fprintln(os.Stderr, "setpeer: -pub か -endpoint が要る")
		return 2
	}
	if err := config.SetPeer(*dir, *pub, eps); err != nil {
		fmt.Fprintf(os.Stderr, "setpeer: %v\n", err)
		return 1
	}
	fmt.Println("設定を更新した")
	return 0
}

func cmdPubkey(args []string) int {
	fs := flag.NewFlagSet("pubkey", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	fs.Parse(args)
	l, err := config.Load(*dir, config.LoadOpt{AllowIncomplete: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pubkey: %v\n", err)
		return 1
	}
	fmt.Println(l.PublicKey())
	return 0
}

// cmdCheck は設定を検証し、鍵以外の要点を「名前=値」の行で出す (テストスクリプトが読む)。
// -etc を付けると、常駐用の設定ディレクトリの有効なプロファイル (serve が読むもの) を対象にする。
func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	etc := fs.String("etc", "", "常駐用の設定ディレクトリ (指定すると、-dir の代わりに、有効なプロファイルを調べる)")
	fs.Parse(args)
	var l *config.Loaded
	var err error
	if *etc != "" {
		var peers []*config.Loaded
		peers, err = loadServiceConfig(*etc)
		if err == nil {
			l = peers[0]
		}
	} else {
		l, err = config.Load(*dir, config.LoadOpt{AllowIncomplete: true})
	}
	if err != nil {
		fmt.Printf("check=ng %v\n", err)
		return 1
	}
	host, carrier := config.MACs(l.Static.Public)
	fmt.Printf("dir=%s\nrole=%s\npublic_key=%s\n", l.Dir, l.Role, l.PublicKey())
	if l.Profile != "" {
		fmt.Printf("profile=%s\n", l.Profile)
	}
	if l.PeerStatic != nil {
		peerHost, _ := config.MACs(l.PeerStatic)
		fmt.Printf("peer_public_key=%s\npeer_host_mac=%s\n", l.PeerPublicKey, peerHost)
	} else {
		fmt.Println("peer_public_key=(未設定)")
	}
	if l.PSK != nil {
		fmt.Println("psk=あり")
	} else {
		fmt.Println("psk=なし")
	}
	fmt.Printf("listen=%s\nendpoints=%s\n", l.Listen, strings.Join(l.Endpoints, ","))
	fmt.Printf("host_cidr=%s\nhost_if=%s\ncarrier_if=%s\nmtu=%d\nhost_mac=%s\ncarrier_mac=%s\n", l.HostCIDR, l.HostIf, l.CarrierIf, l.MTU, host, carrier)
	fmt.Printf("keepalive_sec=%d\nrekey_sec=%d\ndead_sec=%d\n", l.KeepaliveSec, l.RekeySec, l.DeadSec)
	if *etc == "" { // -etc の読み込みは、欠けたものを許さない (上で確かめ終えている)
		if _, err := config.Load(*dir, config.LoadOpt{}); err != nil {
			fmt.Printf("check=incomplete %v\n", err)
			return 1
		}
	}
	fmt.Println("check=ok")
	return 0
}

// cmdTune は鍵以外の設定値を書き換える (ポートや時間の調整。設定ファイルを手で編集しなくて済むように)。
func cmdTune(args []string) int {
	fs := flag.NewFlagSet("tune", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	listen := fs.String("listen", "", "UDP を束縛するアドレス (例 :47800)")
	hostIf := fs.String("host-if", "", "ホスト側の feth 名")
	carrierIf := fs.String("carrier-if", "", "搬送側の feth 名")
	cidr := fs.String("host-cidr", "", "トンネル内の自機のアドレス (例 10.99.1.1/24)")
	keepalive := fs.Int("keepalive", 0, "生存確認の間隔 (秒)")
	rekey := fs.Int("rekey", 0, "鍵を更新する間隔 (秒)")
	dead := fs.Int("dead", 0, "応答が途絶えたと見なすまでの秒数")
	mtu := fs.Int("mtu", 0, "feth の MTU")
	fs.Parse(args)
	err := config.Tune(*dir, func(f *config.File) {
		if *listen != "" {
			f.Listen = *listen
		}
		if *hostIf != "" {
			f.HostIf = *hostIf
		}
		if *carrierIf != "" {
			f.CarrierIf = *carrierIf
		}
		if *cidr != "" {
			f.HostCIDR = *cidr
		}
		if *keepalive > 0 {
			f.KeepaliveSec = *keepalive
		}
		if *rekey > 0 {
			f.RekeySec = *rekey
		}
		if *dead > 0 {
			f.DeadSec = *dead
		}
		if *mtu > 0 {
			f.MTU = *mtu
		}
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tune: %v\n", err)
		return 1
	}
	fmt.Println("設定を更新した")
	return 0
}
