import SwiftUI

/// パネルのプロファイルの欄: 公開用の状態ファイルから読んだ一覧と、切り替え・追加・削除・名前の変更。
/// 表示は管理者の確認なし。操作 (lovyanvpnctl switch / add-profile / remove-profile / rename-profile) だけが、管理者の確認を挟む。
/// 追加する内容 (相手の公開鍵・事前共有鍵を含む JSON) は、クリップボードから読み込み、画面には値を出さない。
struct ProfilesSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        let ev = model.evaluation
        let info = profilesInfo(ev)
        let rows = model.profileRowList
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("プロファイル").font(.callout).bold()
                Spacer()
                if model.profileEdit == nil {
                    Button("追加…") { model.beginAddProfile() }.controlSize(.small).disabled(model.busy != nil)
                }
            }
            // 追加・名前の変更の入力中は、一覧の代わりに入力の欄を出す (両方を並べると、タブが既定の高さに収まらない)。
            // 一覧は、実行するか取り消すと戻る。名前の重なりは、実行するときに検査して理由を出す。
            if let edit = model.profileEdit {
                editor(edit)
            } else if !rows.isEmpty {
                VStack(alignment: .leading, spacing: 3) {
                    ForEach(rows, id: \.name) { row in
                        HStack(spacing: 6) {
                            Text(row.name).textSelection(.enabled).lineLimit(1).truncationMode(.middle)
                            if !row.mark.isEmpty {
                                Text(row.mark).font(.caption).foregroundColor(.secondary).lineLimit(1)
                            }
                            Spacer(minLength: 4)
                            Button("切り替え") { model.switchProfile(row.name) }
                                .disabled(!row.canSwitch).help(row.canSwitch ? "このプロファイルに切り替えて、起動し直す" : "既に有効、または切り替え済み")
                            Button { model.beginRenameProfile(row.name) } label: { Image(systemName: "pencil") }.help("名前を変える")
                            Button { model.removeProfile(row.name) } label: { Image(systemName: "trash") }
                                .disabled(!row.canRemove).help(row.canRemove ? "このプロファイルを削除する" : row.removeNote)
                        }
                        .controlSize(.small)
                    }
                }
                .font(.callout)
                .opacity(ev.health == .unknown ? 0.6 : 1)
                // 削除できない理由は、ボタンの上に止めたときの説明のほかに、欄にも 1 行で出す
                Text((ev.health == .unknown ? "最後に読めた内容 (今の一覧とは限らない)。" : "") + "有効なプロファイルは削除できない (先に、別のプロファイルへ切り替える)。")
                    .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            if !info.note.isEmpty {
                Text(info.note).font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            if !model.switchNote.isEmpty {
                Text(model.switchNote).font(.caption).foregroundColor(model.pendingSwitch.isConfirmedNote ? .green : .orange)
                    .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder
    private func editor(_ edit: AppModel.ProfileEdit) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            switch edit {
            case .add:
                HStack(spacing: 6) {
                    Text("追加する名前").font(.caption).foregroundColor(.secondary)
                    TextField("名前", text: $model.profileNameDraft).textFieldStyle(.roundedBorder).autocorrectionDisabled()
                }
                HStack(spacing: 6) {
                    Button("クリップボードから読み込む") { model.pasteProfileJSON() }
                    Text(model.profileJSON == nil ? "内容 (JSON) は未読み込み" : "読み込み済み").font(.caption).foregroundColor(.secondary)
                }
                if !model.profileJSONNote.isEmpty {
                    Text(model.profileJSONNote).font(.caption).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
                }
                Text("内容は、相手の公開鍵・事前共有鍵を含む完全な JSON を別に用意してコピーし、ここで読み込む (形は packaging/README.md の「プロファイル」)。読み込んだ内容は、そのまま root 側へ渡し、検査は root 側が行う。値は画面に出さない。クリップボードには残るので、済んだら別のものをコピーして消す。")
                    .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            case .rename(let old):
                HStack(spacing: 6) {
                    Text("\(old) の新しい名前").font(.caption).foregroundColor(.secondary).lineLimit(1).truncationMode(.middle)
                    TextField("新しい名前", text: $model.profileNameDraft).textFieldStyle(.roundedBorder).autocorrectionDisabled()
                }
            }
            Text("名前は、\(profileNameRule)。").font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            if !model.profileErrors.isEmpty {
                Text("実行しない (入力を直す):\n" + model.profileErrors.joined(separator: "\n"))
                    .font(.caption).foregroundColor(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
            }
            HStack {
                Button(edit == .add ? "追加…" : "名前を変える…") { model.applyProfileEdit() }
                Button("取り消し") { model.cancelProfileEdit() }
                Spacer()
            }
        }
        .controlSize(.small)
        .disabled(model.busy != nil)
    }
}

/// パネルの AirPlay 連動の欄: 今の設定値 (管理者の確認なしで読む) と、トンネルの状態とのずれ。
/// 設定を書き換えるのは、開始・停止・再起動のボタンと、ここの「同期する」だけ (どれも管理者の確認を挟む)。
struct AirPlaySection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        let link = model.airPlay
        VStack(alignment: .leading, spacing: 6) {
            Text("AirPlay 連動").font(.callout).bold()
            Toggle("VPN の開始・停止に合わせて AirPlay 設定を切り替える", isOn: $model.airPlayLinkEnabled)
                .toggleStyle(.checkbox).controlSize(.small).disabled(model.busy != nil)
            if model.airPlayLinkEnabled {
                Text(link.text).font(.callout).foregroundColor(link.mismatch ? .orange : .primary)
                    .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                if let on = link.syncTo {
                    Button(on ? "同期する (設定をオンにする)…" : "同期する (設定を削除する)…") { model.syncAirPlay() }
                        .controlSize(.small).disabled(model.busy != nil)
                }
                Text("開始・再起動で設定 (forceAirPlay2NTP) をオンにし、停止で削除する。そのたびに AirPlay と音声のヘルパーを再起動するので、再生中の音が途切れることがある。")
                    .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            } else if model.airPlaySetting == .on {
                Text("連動はオフだが、システム設定 (forceAirPlay2NTP) はオンのまま残っている。")
                    .font(.caption).foregroundColor(.orange).fixedSize(horizontal: false, vertical: true)
                Button("設定を削除する…") { model.removeAirPlaySetting() }
                    .controlSize(.small).disabled(model.busy != nil)
            } else {
                Text("オフ (開始・停止時に macOS の AirPlay 設定を変更しない)。")
                    .font(.caption2).foregroundColor(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}
