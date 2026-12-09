import Foundation

// lovyanvpnctl の実行。開始・停止・再起動・記録の末尾は root が要るので、macOS 標準の管理者の確認 (パスワードの
// ダイアログ) を挟んで実行する。確認は AppleScript の「do shell script … with administrator privileges」に任せる
// (このアプリはパスワードを受け取らない・保存しない)。
//
// 実行するのは、固定の場所の lovyanvpnctl に、次の形の引数を渡すものだけ (ctlArgsAllowed が、実行の直前に確かめる):
//   start / stop / restart / log 行数 / set-endpoints 接続先の一覧 / set-listen ポート
//   switch 名前 / add-profile 名前 / remove-profile 名前 / rename-profile 旧 新
// 利用者が入力した文字列が入るのは set-endpoints と set-listen の値 (ちょうど 1 つの引数) と、プロファイルの名前だけで、
// Settings.swift・Profiles.swift の検査を通ったもの (ValidatedEndpoints / ValidatedPort / ValidatedProfileName) からしか
// 組み立てられない。検査を通る値は、半角の英数字と「. - : ,」だけでできている。root 側 (lovyanvpnctl とバイナリ) も、
// 同じ検査をもう一度行う。add-profile の内容 (JSON) は引数にせず、標準入力で渡す (Profiles.swift)。内容を置いた一時ファイルは、
// 実行する側 (root) が安全に開いて調べ、その fd から読む (下の「標準入力に渡すファイルの、実行する側での安全な読み取り」)。
//
// 開始・停止・再起動は、lovyanvpnctl が成功したあと、同じ管理者の確認の中で AirPlay 連動の設定を合わせる (AirPlay.swift)。
// 続けて実行するコマンドは固定の文字列で、利用者の入力は入らない。

/// lovyanvpnctl の既定の場所。
public let defaultCtlPath = "/usr/local/lovyanvpn/bin/lovyanvpnctl"

/// 利用者がボタンで行う操作。
public enum CtlAction: String, CaseIterable {
    case start, stop, restart

    public var title: String {
        switch self {
        case .start: return "開始"
        case .stop: return "停止"
        case .restart: return "再起動"
        }
    }
}

/// 設定の書き換え (利用者が「適用」を押したときだけ)。値は、検査を通ったものからしか作れない。
/// 開始・停止・再起動 (CtlAction) とは別の型にしてある: ボタンの一覧 (CtlAction.allCases) に混ざらない。
public enum CtlSetting: Equatable {
    case endpoints(ValidatedEndpoints)
    case listen(ValidatedPort)
    case mtu(ValidatedMTU)

    public var verb: String {
        switch self {
        case .endpoints: return "set-endpoints"
        case .listen: return "set-listen"
        case .mtu: return "set-mtu"
        }
    }

    /// lovyanvpnctl に渡す引数: 固定の語と、値を 1 つ。
    public var args: [String] {
        switch self {
        case .endpoints(let v): return [verb, v.argument]
        case .listen(let v): return [verb, v.argument]
        case .mtu(let v): return [verb, v.argument]
        }
    }

    public var title: String {
        switch self {
        case .endpoints: return "接続先の適用"
        case .listen: return "待ち受けポートの適用"
        case .mtu: return "MTU の適用"
        }
    }

    var prompt: String {
        switch self {
        case .endpoints(let v): return "LovyanVPN が接続先の設定を書き換えます (\(v.items.count) 件)。反映は再起動後です。"
        case .listen(let v): return "LovyanVPN が待ち受けポートの設定を \(v.port) に書き換えます。反映は再起動後です。"
        case .mtu(let v): return "LovyanVPN が MTU の設定を \(v.mtu) に書き換えます。反映は再起動後です。"
        }
    }
}

/// lovyanvpnctl に渡してよい引数の形か (許可リスト)。実行の直前に、どの経路から来た引数にも当てる。
///   start / stop / restart          引数なし
///   log N                           N は 1〜5000 の整数
///   set-endpoints 値 / set-listen 値  値はちょうど 1 つで、Settings.swift の検査を通り、検査した文字列と一致するもの
///   switch 名前 / add-profile 名前 / remove-profile 名前   名前はちょうど 1 つで、プロファイルの名前の規則に合うもの
///   rename-profile 旧 新              名前はちょうど 2 つで、どちらも規則に合い、互いに違うもの
public func ctlArgsAllowed(_ args: [String]) -> Bool {
    guard let verb = args.first else { return false }
    switch verb {
    case "start", "stop", "restart":
        return args.count == 1
    case "log":
        guard args.count == 2, let n = parsePortStrict(args[1]) else { return false } // 先頭の 0・符号・空白を受けない整数
        return n <= 5000
    case "set-endpoints":
        guard args.count == 2, case .success(let v) = validateEndpointArgument(args[1]) else { return false }
        return v.argument == args[1]
    case "set-listen":
        guard args.count == 2, case .success(let v) = validateListenPort(args[1]) else { return false }
        return v.argument == args[1]
    case "set-mtu":
        guard args.count == 2, case .success(let v) = validateMTU(args[1]) else { return false }
        return v.argument == args[1]
    case "switch", "add-profile", "remove-profile":
        guard args.count == 2, case .success(let v) = validateProfileName(args[1]) else { return false }
        return v.name == args[1]
    case "rename-profile":
        guard args.count == 3, case .success(let a) = validateProfileName(args[1]), case .success(let b) = validateProfileName(args[2]) else { return false }
        return a.name == args[1] && b.name == args[2] && a != b
    default:
        return false
    }
}

/// 実行の結果。
public struct CtlResult: Equatable {
    public var ok: Bool
    public var cancelled: Bool   // 管理者の確認を利用者が取り消した
    public var output: String    // 標準出力と標準エラー (失敗のときは理由)
    /// AirPlay 連動の設定の結果 (設定を合わせる操作のときだけ。ok が true でも、これが失敗のことがある)。
    public var airplay: AirPlayOutcome? = nil
}

/// 実行の仕方。
public enum CtlMode: Equatable {
    case admin    // 管理者の確認を挟んで root で実行する (通常)
    case script   // 試験用: 同じ AppleScript の経路を、管理者の確認なしで通す
    case direct   // 試験用: 直接実行する
}

/// シェルの単語として安全に渡すための引用 ('…' で囲み、中の ' は '\'' にする)。
public func shellQuote(_ s: String) -> String {
    "'" + s.replacingOccurrences(of: "'", with: "'\\''") + "'"
}

/// AppleScript の文字列リテラルにする (\ と " を逃がす)。
public func appleScriptString(_ s: String) -> String {
    "\"" + s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") + "\""
}

// ---------------------------------------------------------------- 標準入力に渡すファイルの、実行する側での安全な読み取り
//
// add-profile の内容は、利用者の一時ファイルから標準入力で渡す。ファイルを開くのは、コマンドを実行する側 (管理者の確認を
// 挟む実行では root)。アプリが書き終えてから、root が開くまでの間に、所有者である利用者 (同じ uid のほかのプロセス) は、
// その名前を別のもの (symlink・FIFO・別のファイル) に置き換えられる。そこで、シェルの「< 名前」で開き直すことはせず、
// 実行する側で次のとおりに開く (safeStdinScript。zsh の zsh/system・zsh/stat を使う固定の文字列):
//   1. symlink をたどらず (O_NOFOLLOW)、待ちに入らない形 (O_NONBLOCK。FIFO でも止まらない) で開く
//   2. 開いた fd そのものを調べる (fstat): 通常ファイルで、所有者がアプリを動かしている利用者で、リンク数が 1 で、
//      大きさが上限以内
//   3. その同じ fd から、上限 + 1 バイトまでを読んで、lovyanvpnctl の標準入力へ渡す (名前では開き直さない。+1 は、調べた
//      あとに伸びた場合に、切り詰めて渡すのではなく、root 側の大きさの検査に断らせるため)
// 途中のディレクトリが置き換えられた場合も、開いた fd の所有者の検査で、利用者自身のファイルしか読まない
// (root だけが読めるファイルを、root の権限で読んで渡すことが無い)。作成時に O_NOFOLLOW・O_EXCL を付けたことは、
// 読むときの安全の根拠にしない。

/// 標準入力のファイルを安全に開いて渡すのに使うシェル (固定の絶対パス)。
public let safeStdinShell = "/bin/zsh"
/// 安全に開けなかったときに出す目印 (あとに理由の語が続く) と、そのときの終了コード。
public let safeStdinMarker = "@@lovyanvpn-stdin=refused:"
public let safeStdinExit: Int32 = 96

/// 実行する側でファイルを開いて調べ、同じ fd から標準入力へ渡す zsh のスクリプト (固定の文字列。利用者の入力は入らない)。
/// 引数: $1 = ファイル、$2 = 所有者であるべき uid、$3 = 大きさの上限 (バイト)、$4 以降 = 実行するコマンドと、その引数。
/// 終了コードは、実行したコマンドのもの。開けない・検査に通らない場合は、目印と理由の語を出して safeStdinExit で終わる
/// (コマンドは実行しない)。
public let safeStdinScript = [
    "zmodload zsh/system zsh/stat 2>/dev/null || { print -r -- \"\(safeStdinMarker)module\"; exit \(safeStdinExit) }",
    "typeset -A st",
    "sysopen -r -o nofollow,nonblock -u fd -- $1 2>/dev/null || { print -r -- \"\(safeStdinMarker)open\"; exit \(safeStdinExit) }",
    "zstat -H st -f $fd 2>/dev/null || { print -r -- \"\(safeStdinMarker)stat\"; exit \(safeStdinExit) }",
    "(( (st[mode] & 8#170000) == 8#100000 )) || { print -r -- \"\(safeStdinMarker)type\"; exit \(safeStdinExit) }",
    "(( st[uid] == $2 )) || { print -r -- \"\(safeStdinMarker)owner\"; exit \(safeStdinExit) }",
    "(( st[nlink] == 1 )) || { print -r -- \"\(safeStdinMarker)links\"; exit \(safeStdinExit) }",
    "(( st[size] <= $3 )) || { print -r -- \"\(safeStdinMarker)size\"; exit \(safeStdinExit) }",
    "max=$3",
    "shift 3",
    "/usr/bin/head -c $(( max + 1 )) <&$fd | \"$@\"",
    "exit $pipestatus[2]",
].joined(separator: "; ")

/// 実行の出力から、「標準入力のファイルを安全に開けなかった」の理由の語を取り出す (目印が無ければ nil)。
public func safeStdinRefusal(_ output: String) -> String? {
    guard let r = output.range(of: safeStdinMarker) else { return nil }
    let code = output[r.upperBound...].prefix { $0.isASCII && $0.isLetter }
    return code.isEmpty ? nil : String(code)
}

/// 理由の語を、表示する文にする。
public func safeStdinProblem(_ code: String) -> String {
    switch code {
    case "module": return "ファイルを安全に開くための機能 (zsh の zsh/system・zsh/stat) を使えない"
    case "open": return "開けない (書いたあとに、symlink に置き換えられた・消された、など)"
    case "stat": return "開いたファイルを調べられない"
    case "type": return "通常ファイルでない (書いたあとに、別の種類のものに置き換えられた)"
    case "owner": return "所有者が、このアプリを動かしている利用者でない"
    case "links": return "ほかの名前 (ハードリンク) を持つファイル"
    case "size": return "大きすぎる"
    default: return "理由: \(code)"
    }
}

/// lovyanvpnctl を実行するシェルのコマンドを作る。標準エラーも結果に含める (2>&1)。
/// stdinFile があれば、その内容を標準入力に渡す: シェルの「< 名前」では開かず、実行する側で安全に開いて調べ、同じ fd から
/// 渡す (上の safeStdinScript。stdinOwner = 所有者であるべき uid、stdinMax = 大きさの上限)。
/// then があれば、lovyanvpnctl が成功したときだけ続けて実行する (失敗したら、lovyanvpnctl の終了コードのまま終わり、then には進まない)。
public func ctlShellCommand(path: String, args: [String], stdinFile: String? = nil, stdinOwner: uid_t = getuid(),
                            stdinMax: Int = maxProfileBytes, then: String? = nil) -> String {
    var words = [path] + args
    if let f = stdinFile {
        // zsh -f: 利用者の設定ファイルを読まない。-c のあとの最初の語は、スクリプトの名前 ($0)
        words = [safeStdinShell, "-f", "-c", safeStdinScript, "lovyanvpn-stdin", f, String(stdinOwner), String(stdinMax)] + words
    }
    var cmd = words.map(shellQuote).joined(separator: " ") + " 2>&1"
    if let t = then { cmd += " || exit $?; " + t }
    return cmd
}

/// 実行する AppleScript を作る。標準エラーも結果に含める (2>&1)。
public func ctlAppleScript(path: String, args: [String], admin: Bool, prompt: String) -> String {
    shellAppleScript(command: ctlShellCommand(path: path, args: args), admin: admin, prompt: prompt)
}

/// シェルのコマンド 1 つを実行する AppleScript を作る。
public func shellAppleScript(command cmd: String, admin: Bool, prompt: String) -> String {
    var s = "do shell script " + appleScriptString(cmd)
    if admin {
        s += " with prompt " + appleScriptString(prompt) + " with administrator privileges"
    }
    // 付けないと、出力の改行が CR に置き換えられる (記録の末尾が 1 行に潰れる)
    return s + " without altering line endings"
}

/// osascript の失敗の出力から、理由の部分を取り出す。
/// 形: 「0:123: execution error: <コマンドの出力> (1)」。取り消しは「… User canceled. (-128)」。
public func parseOSAError(_ stderr: String) -> (message: String, code: Int?) {
    var msg = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
    if let r = msg.range(of: "execution error: ") {
        msg = String(msg[r.upperBound...])
    }
    var code: Int?
    if msg.hasSuffix(")"), let open = msg.lastIndex(of: "(") {
        let inside = msg[msg.index(after: open)..<msg.index(before: msg.endIndex)]
        if let n = Int(inside) {
            code = n
            msg = String(msg[..<open]).trimmingCharacters(in: .whitespacesAndNewlines)
        }
    }
    return (msg, code)
}

// ---------------------------------------------------------------- root で実行する前の検査
//
// 管理者の確認を出す前に、実行する lovyanvpnctl が「管理者だけが変えられるもの」かを、/ から最終ファイルまでの全要素で
// 確かめる。最終ファイルだけを見ると、途中の symlink や、利用者が書ける親ディレクトリ (中身を差し替えられる)、
// 書き込みを許す ACL を見落とす。基準はデーモン側の場所の検査 (cmd/lovyanvpn の checkChain / checkOwnedFile /
// checkACL) と揃えてある。調べるのは属性だけで、対象を実行して確かめることはしない。
// 検査のあと実行までの間に差し替えられるのは、この検査を通った配置では root だけになる。

/// 拡張 ACL の読み取りの結果。
public enum ACLRead: Equatable {
    case kinds([UInt32])   // 項目の種類を順に (ACL が無ければ空)。1 = 許可、2 = 拒否 (deny)
    case failed(String)    // 読めなかった理由
}

/// 経路の 1 要素について調べた内容 (symlink はたどらない)。
public struct PathFacts: Equatable {
    public var mode: mode_t
    public var uid: uid_t
    public var acl: ACLRead

    public init(mode: mode_t, uid: uid_t, acl: ACLRead) {
        self.mode = mode
        self.uid = uid
        self.acl = acl
    }
}

/// 経路の 1 要素を調べた結果。試験では、実ファイルの代わりにこれを直接作る (root 所有の配置は試験で作れないため)。
public enum PathInspection: Equatable {
    case missing
    case failed(String)
    case found(PathFacts)
}

/// ACL の項目の種類のうち、権限を取り上げるもの (KAUTH_ACE_DENY)。これ以外 (許可ほか) は通さない。
public let aclKindDeny: UInt32 = 2

/// getattrlist(ATTR_CMN_EXTENDED_SECURITY) の結果 (全体の長さ(4)、データの位置(4)・長さ(4)、データ) から、ACL の項目の
/// 種類を取り出す。読み取れない形は、ACL なしと読まずに nil で返す。
///   データ = struct kauth_filesec: magic(4) 所有者の GUID(16) グループの GUID(16) 項目の数(4) ACL のフラグ(4) 項目 × 数
///   項目 = 相手の GUID(16) フラグ(4) 権限(4)。フラグの下位 4 ビットが種類。
public func parseFilesec(_ buf: [UInt8]) -> [UInt32]? {
    func le32(_ i: Int) -> UInt32 {
        UInt32(buf[i]) | UInt32(buf[i + 1]) << 8 | UInt32(buf[i + 2]) << 16 | UInt32(buf[i + 3]) << 24
    }
    let headerLen = 4 + 16 + 16 + 4 + 4, aceLen = 16 + 4 + 4
    guard buf.count >= 12 else { return nil }
    let total = Int(le32(0))
    guard total >= 12, total <= buf.count else { return nil } // 長すぎて収まらなかった場合も、ここで止める
    let off = Int(Int32(bitPattern: le32(4))) + 4              // 位置は、この 8 バイトの組の先頭から数える
    let n = Int(le32(8))
    if n == 0 { return [] }                                    // ACL なし
    guard off >= 12, n >= headerLen, off + n <= total else { return nil }
    guard le32(off) == 0x012c_c16d else { return nil }         // KAUTH_FILESEC_MAGIC
    let count = le32(off + 36)
    if count == 0xffff_ffff { return [] }                      // KAUTH_FILESEC_NOACL
    guard count <= 128, headerLen + Int(count) * aceLen <= n else { return nil } // KAUTH_ACL_MAX_ENTRIES
    return (0..<Int(count)).map { le32(off + headerLen + $0 * aceLen + 16) & 0xf }
}

/// path (symlink はたどらない) の拡張 ACL の項目の種類を読む。
public func readACLKinds(_ path: String) -> ACLRead {
    var al = attrlist()
    al.bitmapcount = UInt16(ATTR_BIT_MAP_COUNT)
    al.commonattr = attrgroup_t(ATTR_CMN_EXTENDED_SECURITY)
    var buf = [UInt8](repeating: 0, count: 16 << 10) // 最大でも 12 + 44 + 128 × 24 バイトなので十分
    let rc = buf.withUnsafeMutableBytes { raw in
        getattrlist(path, &al, raw.baseAddress, raw.count, UInt32(FSOPT_NOFOLLOW))
    }
    if rc != 0 { return .failed(String(cString: strerror(errno))) }
    guard let kinds = parseFilesec(buf) else { return .failed("読み取り結果の形が想定と違う") }
    return .kinds(kinds)
}

/// 経路の 1 要素を、実際のファイルシステムで調べる。
public func inspectPath(_ path: String) -> PathInspection {
    var st = stat()
    if lstat(path, &st) != 0 {
        return errno == ENOENT ? .missing : .failed(String(cString: strerror(errno)))
    }
    return .found(PathFacts(mode: st.st_mode, uid: st.st_uid, acl: readACLKinds(path)))
}

/// root で実行してよいファイルか (管理者の確認を挟む前に確かめる)。よければ nil、だめなら理由。
/// / から path までの全要素が、次を満たすこと:
///   - symlink でない実物 (途中はディレクトリ、最後は通常ファイル)
///   - 所有者が root
///   - グループ・他人が書けない
///   - 権限を与える ACL の項目が無い (deny だけなら通す。ACL を読めなければ通さない)
/// 最後のファイルは、加えて実行できること。path は絶対パスで、. や .. や重複した / を含まない書き方に限る。
/// alsoOwner と inspect は試験用 (通常は付けない): root 所有の配置を作れない試験で、所有者の代役と、調べた内容の代役を渡す。
public func checkRootOwnedExecutable(_ path: String, alsoOwner: uid_t? = nil,
                                     inspect: (String) -> PathInspection = inspectPath) -> String? {
    let parts = path.dropFirst().split(separator: "/", omittingEmptySubsequences: false).map(String.init)
    if !path.hasPrefix("/") || path == "/" || path.contains("\0") || parts.contains(where: { $0.isEmpty || $0 == "." || $0 == ".." }) {
        return "\(path): 絶対パスを、. や .. を含まない形で指定する"
    }
    var cur = "/"
    for i in -1..<parts.count {
        if i >= 0 { cur += (cur == "/" ? "" : "/") + parts[i] }
        let last = i == parts.count - 1
        let f: PathFacts
        switch inspect(cur) {
        case .missing: return "\(cur) が無い (lovyanvpn が導入されていない)"
        case .failed(let why): return "\(cur) を調べられない: \(why)"
        case .found(let facts): f = facts
        }
        let type = f.mode & S_IFMT
        if type == S_IFLNK { return "\(cur) が symlink (\(path) までの経路に symlink を置かない)" }
        if !last && type != S_IFDIR { return "\(cur) がディレクトリでない" }
        if last && type != S_IFREG { return "\(cur) が通常ファイルでない" }
        if f.uid != 0 && f.uid != alsoOwner { return "\(cur) の所有者が root でない (uid \(f.uid))" }
        if f.mode & 0o022 != 0 { return "\(cur) を、グループか他人が書ける (権限 \(String(f.mode & 0o7777, radix: 8)))" }
        switch f.acl {
        case .failed(let why): return "\(cur) の ACL を調べられない: \(why)"
        case .kinds(let kinds):
            if let n = kinds.firstIndex(where: { $0 != aclKindDeny }) {
                return "\(cur) の ACL の \(n) 番目の項目が権限を与えている (権限とは別に、管理者以外が書き換えられる。ls -lde で確かめる)"
            }
        }
        if last && f.mode & 0o100 == 0 { return "\(cur) を実行できない" }
    }
    return nil
}

public struct CtlRunner {
    public var path: String
    public var mode: CtlMode
    /// AirPlay 連動の設定に使う道具。nil なら連動しない (lovyanvpnctl だけを実行する)。
    /// 管理者の確認を挟む実行 (admin) では、固定の AirPlayTools.system だけを使う (ほかは実行しない)。
    /// 試験用の実行 (script / direct) では、指定したとき (代役) だけ連動する。実物は指定できない (下の airplayProblem)。
    public var airplay: AirPlayTools?

    public init(path: String = defaultCtlPath, mode: CtlMode = .admin, airplay: AirPlayTools? = nil) {
        self.path = path
        self.mode = mode
        self.airplay = airplay ?? (mode == .admin ? .system : nil)
    }

    /// AirPlay 連動の道具と実行の仕方の組み合わせが、許したものか。よければ nil。
    /// root では固定のコマンドだけを実行し、試験用の実行では実物の設定とヘルパーに触れない。
    private var airplayProblem: String? {
        guard let t = airplay else { return nil }
        if mode == .admin && t != .system { return "AirPlay 連動のコマンドが固定のものでない" }
        if mode != .admin && (t.defaults == AirPlayTools.system.defaults || t.killall == AirPlayTools.system.killall
                              || !Set(t.domains).isDisjoint(with: AirPlayTools.system.domains)) {
            return "試験用の実行では、実物の AirPlay の設定とヘルパーに触れない"
        }
        return nil
    }

    /// 開始・停止・再起動。syncAirPlay が true で airplay 道具があるときだけ、lovyanvpnctl が成功したあと同じ管理者の確認の中で
    /// AirPlay 連動の設定を合わせる (開始・再起動 = オン、停止 = オフ)。lovyanvpnctl が失敗したら、設定には触れない。
    /// 結果の ok は lovyanvpnctl の成否。設定の結果は airplay に入る (ok でも .failed / .missing のことがある)。
    public func run(_ action: CtlAction, syncAirPlay: Bool = true) -> CtlResult {
        if let why = airplayProblem { return CtlResult(ok: false, cancelled: false, output: "実行しない: \(why)") }
        let args = [action.rawValue]
        guard syncAirPlay, let tools = airplay else {
            return run(args: args, prompt: "LovyanVPN がトンネルを\(action.title)します。")
        }
        let on = action != .stop
        let then = airPlayShell(tools, on: on)
        let prompt = "LovyanVPN がトンネルを\(action.title)し、AirPlay 連動の設定を\(on ? "オンに" : "オフに")します。"
        var r = run(args: args, prompt: prompt, stdinFile: nil, then: then)
        if r.ok { (r.output, r.airplay) = splitAirPlayMarker(r.output) }
        return r
    }

    /// AirPlay 連動の設定だけを、今のトンネルの状態に合わせ直す (on = オンにする / false = 削除する)。lovyanvpnctl は実行しない。
    /// 結果の ok は、設定を合わせられたかどうか。
    public func syncAirPlay(on: Bool) -> CtlResult {
        if let why = airplayProblem { return CtlResult(ok: false, cancelled: false, output: "実行しない: \(why)") }
        guard let tools = airplay else {
            return CtlResult(ok: false, cancelled: false, output: "実行しない: AirPlay 連動は、この起動では無効 (試験用の起動)")
        }
        var r = runShell(airPlayShell(tools, on: on), prompt: "LovyanVPN が AirPlay 連動の設定を\(on ? "オンに" : "オフに")します。", checkCtl: false)
        if r.ok {
            (r.output, r.airplay) = splitAirPlayMarker(r.output)
            if r.airplay != (on ? .on : .off) { r.ok = false }
        }
        return r
    }

    /// 記録の末尾を読む (lovyanvpnctl log 行数)。
    public func log(lines: Int) -> CtlResult {
        run(args: ["log", String(max(1, min(lines, 5000)))], prompt: "LovyanVPN が記録 (root だけが読める) の末尾を読みます。")
    }

    /// 設定を書き換える (lovyanvpnctl set-endpoints / set-listen)。反映はサービスの再起動後で、ここでは再起動しない。
    /// 開始・停止と同じ実行の経路を通る (管理者の確認の前に、lovyanvpnctl までの全経路の検査を行う)。
    public func apply(_ setting: CtlSetting) -> CtlResult {
        run(args: setting.args, prompt: setting.prompt)
    }

    /// プロファイルの切り替え・削除・名前の変更 (lovyanvpnctl switch / remove-profile / rename-profile)。
    /// 切り替えは、root 側が再起動まで行う。開始・停止と同じ実行の経路を通る。
    public func profile(_ op: ProfileOp) -> CtlResult {
        run(args: op.args, prompt: op.prompt)
    }

    /// プロファイルを足す (lovyanvpnctl add-profile 名前 < JSON)。内容は、貼り付けられたものをそのまま標準入力で渡す
    /// (検査は root 側。事前共有鍵を含むので、引数には書かない: 引数は、ほかの利用者からも見える)。
    /// 標準入力に渡すため、内容を利用者だけが読める一時ファイル (700 のディレクトリの中の 600) に置き、終わったら消す。
    /// 一時ファイルを開いて読むのは、実行する側 (admin では root)。名前では開き直さず、安全に開いて調べた fd から読む
    /// (ctlShellCommand の stdinFile)。置き換えられていた場合は、lovyanvpnctl を実行せずに、理由を返す。
    /// afterWrite は試験用 (通常は付けない): 書き終えてから実行するまでの間に呼ぶ (一時ファイルの場所を渡す。権限の確認と、
    /// その間の置き換えの再現に使う)。
    public func addProfile(_ name: ValidatedProfileName, json: String, tempRoot: String = NSTemporaryDirectory(),
                           afterWrite: ((String) -> Void)? = nil) -> CtlResult {
        let args = ["add-profile", name.name]
        guard ctlArgsAllowed(args) else {
            return CtlResult(ok: false, cancelled: false, output: "実行しない: 検査を通らない名前")
        }
        if mode == .admin, let why = checkRootOwnedExecutable(path) { // 内容を書き出す前に確かめる
            return CtlResult(ok: false, cancelled: false, output: "実行しない: \(why)")
        }
        var template = Array(((tempRoot as NSString).appendingPathComponent("lovyanvpn-add.XXXXXXXX")).utf8CString)
        guard mkdtemp(&template) != nil else {
            return CtlResult(ok: false, cancelled: false, output: "実行しない: 一時ディレクトリを作れない: \(String(cString: strerror(errno)))")
        }
        let dir = String(cString: template)
        let file = dir + "/profile.json"
        defer {
            // 名前が別のもの (symlink・FIFO・空のディレクトリ) に置き換えられていても、その名前だけを消す (symlink の先は消さない)
            if unlink(file) != 0 { rmdir(file) }
            rmdir(dir)
        }
        let fd = open(file, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0o600)
        guard fd >= 0 else {
            return CtlResult(ok: false, cancelled: false, output: "実行しない: 一時ファイルを作れない: \(String(cString: strerror(errno)))")
        }
        let bytes = Array(json.utf8)
        var off = 0
        while off < bytes.count {
            let n = bytes[off...].withUnsafeBytes { write(fd, $0.baseAddress, $0.count) }
            if n <= 0 {
                let why = String(cString: strerror(errno))
                close(fd)
                return CtlResult(ok: false, cancelled: false, output: "実行しない: 一時ファイルに書けない: \(why)")
            }
            off += n
        }
        close(fd)
        afterWrite?(file)
        var r = run(args: args, prompt: "LovyanVPN がプロファイル \(name.name) を追加します。", stdinFile: file, then: nil)
        if !r.ok && !r.cancelled, let code = safeStdinRefusal(r.output) {
            r.output = "実行しない: 追加する内容の一時ファイルを、安全に読めない (\(safeStdinProblem(code)))。プロファイルは追加していない"
        }
        return r
    }

    /// 呼び出しは終わるまで戻らない (停止は、片付けを待つので数秒〜30 秒かかることがある)。画面のスレッドから呼ばない。
    /// 許可リスト (ctlArgsAllowed) に無い形の引数は、どの実行の仕方でも実行しない。
    public func run(args: [String], prompt: String) -> CtlResult {
        run(args: args, prompt: prompt, stdinFile: nil, then: nil)
    }

    /// stdinFile と then は、このファイルの中で組み立てたものだけを渡す (利用者の入力を入れない)。
    private func run(args: [String], prompt: String, stdinFile: String?, then: String?) -> CtlResult {
        guard ctlArgsAllowed(args) else {
            return CtlResult(ok: false, cancelled: false, output: "実行しない: 許可していない操作か、検査を通らない値 (\(args.first ?? "引数なし"))")
        }
        return runShell(ctlShellCommand(path: path, args: args, stdinFile: stdinFile, then: then), prompt: prompt, checkCtl: true)
    }

    /// シェルのコマンド 1 つを、実行の仕方に従って実行する。checkCtl は、lovyanvpnctl を実行するコマンドのとき
    /// (管理者の確認の前に、lovyanvpnctl までの全経路の検査を行う)。
    private func runShell(_ command: String, prompt: String, checkCtl: Bool) -> CtlResult {
        switch mode {
        case .direct:
            let r = exec("/bin/sh", ["-c", command])
            let text = r.status == -1 ? r.err : r.out
            return CtlResult(ok: r.status == 0, cancelled: false, output: text.trimmingCharacters(in: .whitespacesAndNewlines))
        case .admin, .script:
            if mode == .admin, checkCtl, let why = checkRootOwnedExecutable(path) {
                return CtlResult(ok: false, cancelled: false, output: "実行しない: \(why)")
            }
            let script = shellAppleScript(command: command, admin: mode == .admin, prompt: prompt)
            let r = exec("/usr/bin/osascript", ["-e", script])
            if r.status == 0 {
                return CtlResult(ok: true, cancelled: false, output: r.out.trimmingCharacters(in: .whitespacesAndNewlines))
            }
            let e = parseOSAError(r.err)
            if e.code == -128 {
                return CtlResult(ok: false, cancelled: true, output: "取り消した (管理者の確認)")
            }
            var msg = e.message.isEmpty ? "失敗した (理由の出力なし)" : e.message
            if let c = e.code { msg += " (終了コード \(c))" }
            return CtlResult(ok: false, cancelled: false, output: msg)
        }
    }

    private func exec(_ tool: String, _ args: [String]) -> (status: Int32, out: String, err: String) {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: tool)
        p.arguments = args
        let out = Pipe(), err = Pipe()
        p.standardOutput = out
        p.standardError = err
        p.standardInput = FileHandle.nullDevice
        do {
            try p.run()
        } catch {
            return (-1, "", "\(tool) を実行できない: \(error.localizedDescription)")
        }
        // 両方のパイプを、終了を待つ前に読み切る (片方が詰まって止まらないよう、標準エラーは別のスレッドで読む)
        var errData = Data()
        let g = DispatchGroup()
        g.enter()
        DispatchQueue.global().async {
            errData = err.fileHandleForReading.readDataToEndOfFile()
            g.leave()
        }
        let outData = out.fileHandleForReading.readDataToEndOfFile()
        g.wait()
        p.waitUntilExit()
        return (p.terminationStatus, String(decoding: outData, as: UTF8.self), String(decoding: errData, as: UTF8.self))
    }
}
