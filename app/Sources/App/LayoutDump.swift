import AppKit
import SwiftUI

/// --dump-layout: パネルのタブの構成と、各タブの高さの実測を出す (画面は出さない。確認・試験用)。
/// 構成は、画面が辿るのと同じ表 (Core の Layout.swift)。高さは、製品のビューそのものを、スクロールさせない形で、
/// 既定の幅で並べたときの高さ (pt)。状態は --status-path / --airplay-plist のファイルから読み、lovyanvpnctl は実行しない
/// (呼ぶのは、編集の欄を開く・閉じる操作だけ)。
func dumpLayout(_ options: Options) {
    _ = NSApplication.shared
    let model = AppModel(options: options, defaults: nil, initialAirPlayLinkEnabled: true)
    for tab in PanelTab.allCases {
        print("タブ.\(tab.rawValue)=\(tab.title)")
        print("タブ.\(tab.rawValue).欄=\(panelSections(tab).map(\.rawValue).joined(separator: ","))")
    }
    print("既定のタブ=\(PanelState().tab.rawValue)")
    print("幅=\(Int(panelWidth))")
    print("高さ.既定=\(Int(panelDefaultHeight))")
    print("高さ.下限=\(Int(panelMinHeight))")

    /// 高さを測って 1 行で出す。--layout-png があれば、同じ内容を絵にして、そのディレクトリに置く (目で確かめるため)。
    func measure(_ tab: PanelTab, _ variant: String = "") {
        let host = NSHostingView(rootView: PanelView.natural(model: model, tab: tab).background(Color(nsColor: .windowBackgroundColor)))
        let size = host.fittingSize
        host.frame = NSRect(origin: .zero, size: size)
        host.layoutSubtreeIfNeeded()
        let name = "高さ.\(tab.rawValue)" + (variant.isEmpty ? "" : ".\(variant)")
        print("\(name)=\(Int(size.height.rounded(.up)))")
        if let dir = options.layoutPNGDir, let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) {
            host.cacheDisplay(in: host.bounds, to: rep)
            let file = URL(fileURLWithPath: dir).appendingPathComponent("\(name).png")
            try? rep.representation(using: .png, properties: [:])?.write(to: file)
        }
    }
    measure(.status)
    model.beginAddProfile()
    if model.profileEdit != nil { measure(.status, "プロファイルの追加の入力中") }
    model.cancelProfileEdit()
    if let first = model.profileRowList.first {
        model.beginRenameProfile(first.name)
        measure(.status, "プロファイルの名前の変更の入力中")
        model.cancelProfileEdit()
    }
    measure(.settings)
    model.beginEdit()
    if model.draftKind != nil {
        measure(.settings, "編集中")
        // 接続先は、欄の中で 6 件までを並べ、それより多い分は欄の中でスクロールする。高さが最大になるのは 6 件以上のとき
        if model.draftKind == .endpoints {
            while model.draftRows.count < maxEndpoints { model.addRow() }
            measure(.settings, "編集中.接続先\(maxEndpoints)件")
        }
    }
    model.cancelEdit()
    measure(.log)
    // 実際のパネル (ウィンドウに入れる PanelView そのもの) を、既定の大きさの、画面に出さないウィンドウに入れて並べ、
    // 中にできたスクロールの数を数える。「状態」「設定」は 0 (タブの中身がスクロールに切り替わっていない)、
    // 「ログ」は 1 (記録を出す領域だけ)。中身が既定の高さに収まらないときは、1 つ増える。
    let size = NSSize(width: panelWidth, height: panelDefaultHeight)
    for tab in PanelTab.allCases {
        let state = PanelState()
        state.tab = tab
        let host = NSHostingView(rootView: PanelView(model: model, state: state).background(Color(nsColor: .windowBackgroundColor)))
        host.sizingOptions = []
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled, .resizable], backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        window.setContentSize(size)
        host.layoutSubtreeIfNeeded()
        RunLoop.current.run(until: Date().addingTimeInterval(0.05))
        host.layoutSubtreeIfNeeded()
        func scrolls(_ view: NSView) -> Int { (view is NSScrollView ? 1 : 0) + view.subviews.reduce(0) { $0 + scrolls($1) } }
        print("既定の大きさ.\(tab.rawValue)=\(Int(host.frame.width))x\(Int(host.frame.height)) スクロール=\(scrolls(host))")
        if let dir = options.layoutPNGDir, let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) {
            host.cacheDisplay(in: host.bounds, to: rep)
            try? rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: dir).appendingPathComponent("既定の大きさ.\(tab.rawValue).png"))
        }
    }
}
