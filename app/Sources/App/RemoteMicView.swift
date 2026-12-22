import SwiftUI
import AppKit

/// パネルの「リモートマイク」欄 (既定オフ・折りたたみ表示)。
/// initiator (接続元) ではマイク送信・ミュート・宛先 IP・サンプルレート・エコー低減、
/// responder (接続先) ではマイク受信・出力先仮想デバイス選択・共有鍵管理を行う。
struct RemoteMicSection: View {
    @ObservedObject var model: AppModel
    @State private var expanded = false
    @State private var keyInput = ""
    @State private var showKeyInput = false

    private var isResponder: Bool {
        model.evaluation.status?.role == "responder"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 6) {
                Image(systemName: micSymbolName)
                    .foregroundColor(micSymbolColor)
                Text("リモートマイク").font(.callout).bold()
                Text(statusBadge)
                    .font(.caption2)
                    .foregroundColor(badgeColor)
                Spacer()
                if model.remoteMicActive && !isResponder {
                    Button(model.remoteMicMuted ? "解除" : "ミュート") {
                        model.toggleRemoteMicMute()
                    }
                    .controlSize(.small)
                }
                if model.remoteMicActive {
                    Button("停止") { model.stopRemoteMic() }
                        .controlSize(.small)
                } else if model.remoteMicStandby {
                    if !isResponder {
                        Button("送信") { model.startRemoteMic() }
                            .controlSize(.small)
                    }
                    Button(isResponder ? "停止" : "解除") { model.stopRemoteMic() }
                        .controlSize(.small)
                } else {
                    if isResponder {
                        Button("受信待機") { model.startRemoteMic() }
                            .controlSize(.small)
                            .disabled(!remoteMicAllowedByVPN(model.evaluation) || model.remoteMicKeyFingerprint == nil)
                    } else {
                        Button("自動待機") { model.startRemoteMicStandby() }
                            .controlSize(.small)
                            .disabled(!remoteMicAllowedByVPN(model.evaluation) || model.remoteMicKeyFingerprint == nil)
                            .help("接続先でアプリが仮想マイクを開いたときだけ自動でマイクをオンにします")
                        Button("送信") { model.startRemoteMic() }
                            .controlSize(.small)
                            .disabled(!remoteMicAllowedByVPN(model.evaluation) || model.remoteMicKeyFingerprint == nil)
                    }
                }
                Button(expanded ? "閉じる" : "設定…") {
                    expanded.toggle()
                    if expanded && isResponder { model.refreshRemoteMicDevices() }
                }
                .controlSize(.small)
            }

            if model.remoteMicActive {
                HStack(spacing: 6) {
                    ProgressView(value: Double(min(1.0, model.remoteMicLevel * 4.0)))
                        .frame(maxWidth: 140)
                    Text(model.remoteMicDetail)
                        .font(.caption2)
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
            } else if !model.remoteMicDetail.isEmpty {
                Text(model.remoteMicDetail)
                    .font(.caption2)
                    .foregroundColor(isErrorState ? .red : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if expanded {
                expandedSettings
                    .padding(.top, 2)
            }
        }
    }

    private var micSymbolName: String {
        if model.remoteMicActive {
            return model.remoteMicMuted ? "mic.slash.fill" : "mic.fill"
        }
        return model.remoteMicStandby ? "mic.badge.plus" : "mic"
    }

    private var micSymbolColor: Color {
        if model.remoteMicActive {
            return model.remoteMicMuted ? .orange : .red
        }
        if isResponder && model.remoteMicExternalDemand {
            return .orange
        }
        return model.remoteMicStandby ? .accentColor : .secondary
    }

    private var badgeColor: Color {
        if model.remoteMicActive { return .red }
        if isResponder && model.remoteMicExternalDemand { return .orange }
        return model.remoteMicStandby ? .accentColor : .secondary
    }

    private var statusBadge: String {
        switch model.remoteMicState {
        case .idle: return "オフ"
        case .standby:
            if isResponder {
                return model.remoteMicExternalDemand ? "要求中" : "待機中"
            }
            return "自動待機"
        case .connecting: return "接続中…"
        case .active: return isResponder ? "受信中" : (model.remoteMicMuted ? "ミュート中" : "送信中")
        case .error: return "エラー"
        }
    }

    private var isErrorState: Bool {
        if case .error = model.remoteMicState { return true }
        return false
    }

    @ViewBuilder
    private var expandedSettings: some View {
        VStack(alignment: .leading, spacing: 6) {
            // 共有鍵 (ペア別 HMAC 認証)
            HStack(spacing: 6) {
                Text("共有鍵:").font(.caption).foregroundColor(.secondary)
                if let fp = model.remoteMicKeyFingerprint {
                    Text("登録済み (\(fp)…)")
                        .font(.caption).foregroundColor(.primary)
                } else {
                    Text("未設定")
                        .font(.caption).foregroundColor(.orange)
                }
                Spacer()
                Button("生成") {
                    if let hex = model.generateRemoteMicKey() {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(hex, forType: .string)
                    }
                }
                .controlSize(.small)
                .disabled(model.isRemoteMicRunning)
                .help("新しい 32 バイト共有鍵を生成しクリップボードへコピーします")
                if model.remoteMicKeyFingerprint != nil {
                    Button("コピー") {
                        if let hex = model.currentRemoteMicKeyHex() {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(hex, forType: .string)
                        }
                    }
                    .controlSize(.small)
                }
                Button(showKeyInput ? "取消" : "貼付…") {
                    showKeyInput.toggle()
                    keyInput = ""
                }
                .controlSize(.small)
                .disabled(model.isRemoteMicRunning)
            }
            if showKeyInput && !model.isRemoteMicRunning {
                HStack(spacing: 4) {
                    SecureField("64文字の共有鍵を貼り付け", text: $keyInput)
                        .textFieldStyle(.roundedBorder)
                        .font(.caption)
                    Button("保存") {
                        if model.saveRemoteMicKey(hex: keyInput) {
                            showKeyInput = false
                            keyInput = ""
                        }
                    }
                    .controlSize(.small)
                }
            }

            if isResponder {
                // responder (接続先): 仮想出力デバイス選択
                HStack(spacing: 6) {
                    Text("出力先:").font(.caption).foregroundColor(.secondary)
                    if model.remoteMicDevices.isEmpty {
                        Text("仮想マイク未検出 (packaging/install-mic.sh を実行)")
                            .font(.caption2).foregroundColor(.orange)
                    } else {
                        Picker("", selection: $model.remoteMicDeviceUID) {
                            ForEach(model.remoteMicDevices) { dev in
                                Text(dev.name).tag(dev.uid)
                            }
                        }
                        .labelsHidden()
                        .controlSize(.small)
                    }
                    Button("更新") { model.refreshRemoteMicDevices() }
                        .controlSize(.small)
                }
                .disabled(model.isRemoteMicRunning)

                Toggle("VPN 接続中は自動で受信待機", isOn: $model.remoteMicAutoReceive)
                    .font(.caption)
            } else {
                // initiator (接続元): 宛先 IP・サンプルレート・自動停止・ショートカット・エコー低減
                HStack(spacing: 6) {
                    Text("宛先 IP:").font(.caption).foregroundColor(.secondary)
                    TextField(model.resolvedRemoteMicTargetIP(), text: $model.remoteMicTargetIP)
                        .textFieldStyle(.roundedBorder)
                        .autocorrectionDisabled()
                        .font(.caption)
                        .frame(width: 120)
                    Picker("", selection: $model.remoteMicSampleRate) {
                        Text("24kHz").tag(UInt32(24000))
                        Text("48kHz").tag(UInt32(48000))
                    }
                    .labelsHidden()
                    .controlSize(.small)
                    .frame(width: 78)
                }
                .disabled(model.isRemoteMicRunning)

                Toggle("接続先のマイク終了で自動停止", isOn: $model.remoteMicAutoStop)
                    .font(.caption)
                    .disabled(model.isRemoteMicRunning)

                Toggle("ショートカットを有効化 (⌃⌥M 開始/停止・⌃⌥⇧M ミュート)", isOn: $model.remoteMicHotKeyEnabled)
                    .font(.caption)

                Toggle("ノイズ抑制・エコー低減 (VoiceProcessingIO)", isOn: $model.remoteMicVoiceProcessing)
                    .font(.caption)
                    .disabled(model.isRemoteMicRunning)
            }
        }
    }
}
