import SwiftUI

/// パネルの設定の欄: 公開用の状態ファイルから読んだ設定の表示と、編集。
/// 表示は管理者の確認なし。適用 (lovyanvpnctl set-endpoints / set-listen) だけが、管理者の確認を挟む。
/// 鍵・PSK・トンネルのアドレス・インターフェース名は、表示も編集もしない。
struct SettingsSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        let ev = model.evaluation
        let info = settingsInfo(ev)
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("設定").font(.callout).bold()
                Spacer()
                if model.draftKind == nil, info.editable != nil {
                    Button("編集…") { model.beginEdit() }.controlSize(.small).disabled(model.busy != nil || !model.editBlockNote.isEmpty)
                }
            }
            let rows = settingsRows(info)
            if !rows.isEmpty {
                Grid(alignment: .leading, horizontalSpacing: 12, verticalSpacing: 4) {
                    ForEach(rows, id: \.label) { row in
                        GridRow {
                            Text(row.label).foregroundColor(.secondary)
                            Text(row.value).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
                .font(.callout)
                .opacity(ev.health == .unknown ? 0.6 : 1)
                Text((ev.health == .unknown ? "最後に読めた内容 (今の設定とは限らない)。" : "") + settingsBasisNote)
                    .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            if !info.note.isEmpty {
                Text(info.note).font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            if !model.editBlockNote.isEmpty {
                Text(model.editBlockNote).font(.caption).foregroundColor(.orange).fixedSize(horizontal: false, vertical: true)
            }
            if !model.pendingNote.isEmpty {
                Text(model.pendingNote).font(.caption).foregroundColor(.orange).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
            }
            if let kind = model.draftKind {
                editor(kind)
            }
            if ev.status?.role == "initiator" {
                Divider()
                mtuSection(ev)
            }
        }
    }

    @ViewBuilder
    private func mtuSection(_ ev: Evaluation) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("MTU (接続時の希望値)").font(.callout).bold()
                Spacer()
                if !model.editingMTU {
                    Button("変更…") { model.beginEditMTU() }
                        .controlSize(.small)
                        .disabled(model.busy != nil || !model.editBlockNote.isEmpty)
                }
            }
            if let curMTU = ev.status?.mtuValue {
                let effMTU = ev.status?.effectiveMTUValue ?? curMTU
                let mtuLabel = (effMTU != curMTU) ? "\(curMTU) (実効 \(effMTU))" : "\(curMTU)"
                Text("現在の設定: \(mtuLabel)  — 接続先 (responder) と小さい方の MTU に自動で揃います。")
                    .font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            } else {
                Text("現在の設定: 取得できない (旧版のサービス等。変更すると新しい値で保存されます)")
                    .font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            if !model.pendingMTUNote.isEmpty {
                Text(model.pendingMTUNote).font(.caption).foregroundColor(.orange).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
            }
            if model.editingMTU {
                HStack(spacing: 6) {
                    ForEach(mtuPresets, id: \.mtu) { p in
                        Button("\(p.mtu) \(p.label)") { model.selectMTUPreset(p.mtu) }
                            .controlSize(.small)
                    }
                }
                HStack(spacing: 6) {
                    Text("MTU (\(minMTU)〜\(maxMTU))").font(.caption).foregroundColor(.secondary)
                    TextField("1400", text: $model.draftMTU)
                        .textFieldStyle(.roundedBorder)
                        .autocorrectionDisabled()
                        .frame(width: 72)
                }
                if !model.draftMTUErrors.isEmpty {
                    Text("適用しない (入力を直す):\n" + model.draftMTUErrors.joined(separator: "\n"))
                        .font(.caption).foregroundColor(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                }
                HStack {
                    Button("適用…") { model.applyMTU() }
                    Button("取り消し") { model.cancelEditMTU() }
                    Spacer()
                }
                .controlSize(.small)
            }
        }
        .disabled(model.busy != nil)
    }

    @ViewBuilder
    private func editor(_ kind: SettingsKind) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            // 初期値の元が公開値でないとき (保存済みで未反映の値・空) は、その旨を断る
            let basis = draftBasisNote(model.draftBasis)
            if !basis.isEmpty {
                Text(basis).font(.caption2).foregroundColor(model.draftBasis == .saved ? .orange : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            switch kind {
            case .endpoints:
                Text("接続先 (上から順に試す。ホストは IPv4 のアドレスか DNS 名、ポートは 1〜65535。\(maxEndpoints) 件まで)")
                    .font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
                ScrollView {
                    VStack(spacing: 4) {
                        ForEach($model.draftRows) { $row in
                            let id = row.id
                            let index = model.draftRows.firstIndex { $0.id == id } ?? 0
                            HStack(spacing: 4) {
                                TextField("ホスト", text: $row.host).textFieldStyle(.roundedBorder).autocorrectionDisabled()
                                Text(":")
                                TextField("ポート", text: $row.port).textFieldStyle(.roundedBorder).autocorrectionDisabled().frame(width: 62)
                                Button { model.moveRow(id, by: -1) } label: { Image(systemName: "arrow.up") }
                                    .disabled(index == 0).help("1 つ上へ")
                                Button { model.moveRow(id, by: 1) } label: { Image(systemName: "arrow.down") }
                                    .disabled(index >= model.draftRows.count - 1).help("1 つ下へ")
                                Button { model.removeRow(id) } label: { Image(systemName: "minus") }.help("この接続先を削除")
                            }
                            .controlSize(.small)
                        }
                    }
                }
                .frame(height: CGFloat(min(max(model.draftRows.count, 1), 6)) * 26)
                Button("接続先を追加") { model.addRow() }.controlSize(.small).disabled(model.draftRows.count >= maxEndpoints)
            case .listen:
                HStack(spacing: 6) {
                    Text("待ち受けポート (1〜65535)").font(.caption).foregroundColor(.secondary)
                    TextField("ポート", text: $model.draftPort).textFieldStyle(.roundedBorder).autocorrectionDisabled().frame(width: 70)
                }
                Text("変えるのはポートだけ (束縛するアドレスの部分は、今の設定のまま)。").font(.caption2).foregroundColor(.secondary)
            }
            if !model.draftErrors.isEmpty {
                Text("適用しない (入力を直す):\n" + model.draftErrors.joined(separator: "\n"))
                    .font(.caption).foregroundColor(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
            }
            HStack {
                Button("適用…") { model.applySettings() }
                Button("取り消し") { model.cancelEdit() }
                Spacer()
            }
            .controlSize(.small)
            Text("適用は、管理者のパスワードを確認してから設定ファイルを書き換える。反映は再起動後 (自動では再起動しない)。")
                .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
        }
        .disabled(model.busy != nil)
    }
}
