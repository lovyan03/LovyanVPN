import AppKit

/// 記録の末尾を出すウィンドウ (読むだけ。開き直すたびに中身を入れ替える)。
/// パネルの「ログ」のタブで読み込んだ内容を、幅の広い画面で見るためのもの (ここからは読み直さない)。
final class LogWindow {
    private var window: NSWindow?
    private var textView: NSTextView?

    func show(text: String, readAt: Date) {
        if window == nil { build() }
        guard let window = window, let textView = textView else { return }
        textView.string = text
        textView.scrollToEndOfDocument(nil)
        window.title = "LovyanVPN の記録 (末尾。\(Self.stamp(readAt)) に読んだ)"
        NSApp.activate(ignoringOtherApps: true) // Dock に出ないアプリなので、明示して前に出す
        window.makeKeyAndOrderFront(nil)
    }

    private func build() {
        let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 520),
                         styleMask: [.titled, .closable, .resizable, .miniaturizable], backing: .buffered, defer: false)
        w.isReleasedWhenClosed = false
        w.center()
        let scroll = NSTextView.scrollableTextView()
        scroll.frame = w.contentView?.bounds ?? .zero
        scroll.autoresizingMask = [.width, .height]
        if let tv = scroll.documentView as? NSTextView {
            tv.isEditable = false
            tv.isSelectable = true
            tv.font = NSFont.monospacedSystemFont(ofSize: 11, weight: .regular)
            tv.textContainerInset = NSSize(width: 6, height: 6)
            textView = tv
        }
        w.contentView?.addSubview(scroll)
        window = w
    }

    static func stamp(_ at: Date) -> String {
        let f = DateFormatter()
        f.dateFormat = "HH:mm:ss"
        return f.string(from: at)
    }
}
