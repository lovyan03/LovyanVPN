import SwiftUI

/// パネルの、選んでいるタブ。画面の状態 (AppModel) とは別に持つ (編集中の内容は AppModel にあり、タブを切り替えても変わらない)。
final class PanelState: ObservableObject {
    @Published var tab = PanelTab.status
}

/// メニューバーの項目を押すと開くウィンドウの中身 (パネル)。上部のタブで「状態」「設定」「ログ」に分ける。
/// どの欄がどのタブに出るかは、Core の Layout.swift の表 (panelSections) で決まる。
struct PanelView: View {
    @ObservedObject var model: AppModel
    @ObservedObject var state: PanelState

    var body: some View {
        VStack(spacing: 0) {
            tabBar
            // ウィンドウの高さに収まるならそのまま、収まらなければスクロールで出す。既定の高さ (panelDefaultHeight) では、
            // 通常の内容は収まる。スクロールになるのは、利用者がウィンドウを縮めたとき・長い失敗の理由が出た・
            // プロファイルが多い・画面が小さい、のとき
            ViewThatFits(in: .vertical) {
                PanelTabContent(model: model, tab: state.tab)
                ScrollView { PanelTabContent(model: model, tab: state.tab) }
            }
        }
        // ウィンドウより中身が低いときは、上に寄せる。幅は、ウィンドウに合わせて広がる
        .frame(minWidth: CGFloat(panelWidth), maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
    }

    private var tabBar: some View {
        Picker("", selection: $state.tab) {
            ForEach(PanelTab.allCases, id: \.self) { tab in
                // 注意が要る表示 (AirPlay 連動の不一致、まだ見ていない失敗の結果) があるタブは、別のタブを開いていても、見出しの印で分かる
                Text(panelTabLabel(tab, attention: panelTabAttention(tab, airPlayMismatch: model.airPlayLinkEnabled && model.airPlay.mismatch, unseen: model.unseen))).tag(tab)
            }
        }
        .pickerStyle(.segmented)
        .labelsHidden()
        .padding(.horizontal, 12)
        .padding(.top, 12)
        .padding(.bottom, 2)
    }

    /// スクロールさせない場合の、タブ 1 つ分のパネル全体を、既定の幅で並べたもの (高さの実測用。--dump-layout)。
    static func natural(model: AppModel, tab: PanelTab) -> some View {
        let state = PanelState()
        state.tab = tab
        return VStack(spacing: 0) {
            PanelView(model: model, state: state).tabBar
            PanelTabContent(model: model, tab: tab)
        }
        .frame(width: CGFloat(panelWidth))
    }
}

/// タブ 1 つの中身: そのタブの欄を、上から順に、区切り線を挟んで並べる。
struct PanelTabContent: View {
    @ObservedObject var model: AppModel
    let tab: PanelTab

    var body: some View {
        let sections = panelSections(tab)
        VStack(alignment: .leading, spacing: 8) {
            ForEach(Array(sections.enumerated()), id: \.element) { index, section in
                if index > 0 { Divider() }
                sectionView(section)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private func sectionView(_ section: PanelSection) -> some View {
        switch section {
        case .health: HealthSection(model: model)
        case .controls: ControlsSection(model: model)
        case .airPlay: AirPlaySection(model: model)
        case .remoteMic: RemoteMicSection(model: model)
        case .profiles: ProfilesSection(model: model)
        case .settings:
            VStack(alignment: .leading, spacing: 6) {
                SettingsSection(model: model)
                OperationNote(model: model, tab: .settings)
            }
        case .loginItem: LoginItemSection(model: model)
        case .appFooter: AppFooterSection(model: model)
        case .log: LogSection(model: model)
        }
    }
}

/// 操作の実行中の表示と、最後の操作の結果。結果は、その操作があるタブにだけ出す (AppModel.messageTab)。
/// 実行中の表示は、どのタブでも出す (実行中は、どのタブのボタンも押せないので、その理由として)。
/// 見られる前に次の操作が始まった失敗の文 (AppModel.unseen) も、その失敗があったタブに出す。
struct OperationNote: View {
    @ObservedObject var model: AppModel
    let tab: PanelTab

    var body: some View {
        if let busy = model.busy {
            HStack(spacing: 6) {
                ProgressView().controlSize(.small)
                Text("\(busy)を実行中… (管理者の確認が出ていれば、そちらに答える)").font(.caption).foregroundColor(.secondary)
            }
        }
        if let carried = model.unseen.carriedNote(tab) {
            Text(carried)
                .font(.caption)
                .foregroundColor(.red)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        if model.messageTab == tab, !model.message.isEmpty {
            Text(model.message)
                .font(.caption)
                .foregroundColor(model.messageIsError ? .red : .secondary)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// 接続状態の表示: 見出し・補足と、役割ほかの行。
struct HealthSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        let ev = model.evaluation
        let look = AppDelegate.look(ev.health)
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 8) {
                Image(systemName: look.symbol)
                    .font(.title2)
                    .foregroundColor(look.color.map { Color($0) } ?? .secondary)
                Text(ev.headline).font(.headline)
                Spacer()
            }
            if !ev.detail.isEmpty {
                Text(ev.detail).font(.callout).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            let rows = panelRows(ev)
            if !rows.isEmpty {
                if ev.health == .unknown {
                    Text("最後に読めた内容 (今の状態ではない):").font(.caption).foregroundColor(.secondary)
                }
                Grid(alignment: .leading, horizontalSpacing: 12, verticalSpacing: 3) {
                    ForEach(rows, id: \.label) { row in
                        GridRow {
                            Text(row.label).foregroundColor(.secondary)
                            Text(row.value).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
                .font(.callout)
                .opacity(ev.health == .unknown ? 0.6 : 1)
            }
        }
    }
}

/// 開始・停止・再起動と、その結果 (プロファイルの操作・AirPlay 連動の同期の結果も、ここに出す)。
struct ControlsSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                ForEach(CtlAction.allCases, id: \.rawValue) { action in
                    Button(action.title) { model.perform(action) }
                }
                Spacer()
            }
            .disabled(model.busy != nil)
            OperationNote(model: model, tab: .status)
            Text("開始・停止・再起動は、管理者のパスワードを確認してから実行する。停止すると、開始するまで再起動しても始まらない。")
                .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// ログイン時に開く。
struct LoginItemSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            // 切り替えは「登録してあるか」を表す。承認待ち (登録済みで許可が無い) でもオンに見え、オフにして登録を外せる。
            // 許可の有無は、下の行に分けて出す。
            Toggle("ログイン時に開く (ログイン項目に登録)", isOn: Binding(get: { model.loginState.registered }, set: { model.setLogin($0) }))
            Text(model.loginNote).font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            if model.loginState.needsApproval {
                Button("ログイン項目の設定を開く") { model.openLoginSettings() }.controlSize(.small)
            }
        }
    }
}

/// 読んでいる状態ファイルの場所と、アプリの終了。
struct AppFooterSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        HStack {
            Text(model.statusPath).font(.caption2).foregroundColor(.secondary).lineLimit(1).truncationMode(.middle)
            Spacer()
            Button("LovyanVPN を終了") { NSApplication.shared.terminate(nil) }
        }
    }
}

/// 記録の末尾。読むのは、ボタンを押したときだけ (管理者の確認を挟む)。スクロールするのは、記録を出す領域の中だけ。
struct LogSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("ログ (記録の末尾 \(AppModel.logLines) 行)").font(.callout).bold()
                Spacer()
                if model.logText != nil {
                    Button("ウィンドウで開く") { model.openLogWindow() }.help("読み込んだ内容を、幅の広い別のウィンドウに出す (読み直しはしない)")
                }
                Button(model.logText == nil ? "読み込む…" : "読み直す…") { model.showLog() }.disabled(model.busy != nil)
            }
            .controlSize(.small)
            OperationNote(model: model, tab: .log)
            ScrollViewReader { proxy in
                ScrollView {
                    Text(model.logText ?? "まだ読み込んでいない (「読み込む…」を押す)")
                        .font(.system(size: 10, design: .monospaced))
                        .foregroundColor(model.logText == nil ? .secondary : .primary)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(6)
                        .id("log-end")
                }
                // 新しい行は末尾にある。開いたときと読み直したときは、末尾を出す
                .onAppear { proxy.scrollTo("log-end", anchor: .bottom) }
                .onChange(of: model.logReadAt) { _ in proxy.scrollTo("log-end", anchor: .bottom) }
            }
            // ウィンドウを高くした分は、ここが伸びる。並べるときの高さ (収まるかどうかの判定に使う高さ) は panelLogAreaHeight
            .frame(minHeight: CGFloat(panelLogAreaHeight), idealHeight: CGFloat(panelLogAreaHeight), maxHeight: .infinity)
            .background(Color(nsColor: .textBackgroundColor))
            .overlay(RoundedRectangle(cornerRadius: 4).stroke(Color.secondary.opacity(0.3)))
            Text((model.logReadAt.map { "\(LogWindow.stamp($0)) に読んだ内容。" } ?? "")
                 + "読み込みは、管理者のパスワードを確認してから実行する。自動では読み直さない。")
                .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
        }
    }
}
