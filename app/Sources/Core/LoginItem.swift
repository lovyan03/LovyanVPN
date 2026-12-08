import Foundation

// 「ログイン時に開く」(ログイン項目) の状態の表し方。画面と macOS の API (SMAppService) から独立した部分で、
// Tests/ で確かめる。SMAppService.Status からの対応づけは Sources/App/AppModel.swift。
//
// 登録の有無と、実行の許可は別のもの:
//   - 登録: このアプリが register() したかどうか。外すのは unregister()。
//   - 許可: 登録したものを、利用者がシステム設定 > 一般 > ログイン項目 で許しているかどうか。
// 「承認待ち」は「登録はしてあるが、許可が無い」状態なので、登録済みとして扱う (登録を外す操作を選べる)。

public enum LoginItemState: Equatable {
    case enabled            // 登録してあり、許可もある (ログイン時に開く)
    case requiresApproval   // 登録してあるが、許可が無い (ログイン時に開かない)
    case notRegistered      // 登録していない
    case notFound           // macOS が、このアプリのログイン項目を見つけられなかった (原因は分からない)
    case unknown            // このアプリが知らない状態

    /// 登録してあるか (切り替えの表示と、押したときの向きに使う)。
    public var registered: Bool {
        self == .enabled || self == .requiresApproval
    }

    /// システム設定での許可が要るか。
    public var needsApproval: Bool {
        self == .requiresApproval
    }

    /// パネルに出す説明。
    public var text: String {
        switch self {
        case .enabled:
            return "登録済み・許可あり (ログイン時に開く)"
        case .requiresApproval:
            return "登録済み・承認待ち (許可が無いので、ログイン時に開かない。システム設定 > 一般 > ログイン項目 で許可するか、ここで登録を外す)"
        case .notRegistered:
            return "未登録"
        case .notFound:
            return "未登録 (macOS が、このアプリのログイン項目を見つけられないと答えた。まだ登録していない場合のほか、アプリの場所や署名が変わった場合などに出る。原因は特定できない)"
        case .unknown:
            return "不明 (このアプリが知らない状態)"
        }
    }
}

/// パネルの補足の行。note は、直前の操作の結果 (無ければ空)。
public func loginItemNote(_ state: LoginItemState, note: String) -> String {
    note.isEmpty ? state.text : "\(note) — 今の状態: \(state.text)"
}
