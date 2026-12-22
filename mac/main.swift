import AppKit
import WebKit

private let title = "Amoo Desk 2"

private func localURL(_ s: String) -> URL? {
    guard let u = URL(string: s), u.scheme == "http", u.host == "127.0.0.1",
          let port = u.port, (1...65535).contains(port), u.user == nil, u.password == nil else { return nil }
    return u
}

@MainActor
private final class Desk: NSObject, NSApplicationDelegate, WKNavigationDelegate, WKUIDelegate, WKScriptMessageHandler {
    private var window: NSWindow!
    private var web: WKWebView!
    private var home: URL?
    private var child: Process?
    private var stdinPipe: Pipe?
    private var closing = false
    private var reported = false

    func applicationDidFinishLaunching(_ note: Notification) {
        NSApp.appearance = NSAppearance(named: .aqua)
        createMenu()
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.userContentController.add(self, name: "copyText")
        config.userContentController.add(self, name: "pending")
        web = WKWebView(frame: .zero, configuration: config)
        web.navigationDelegate = self
        web.uiDelegate = self
        let bg = NSColor(srgbRed: 246/255, green: 246/255, blue: 248/255, alpha: 1)
        web.underPageBackgroundColor = bg
        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1160, height: 800),
                          styleMask: [.titled, .closable, .miniaturizable, .resizable],
                          backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.title = title
        window.titleVisibility = .hidden
        window.isMovable = true
        window.contentMinSize = NSSize(width: 900, height: 630)
        window.backgroundColor = bg
        window.titlebarAppearsTransparent = true
        window.contentView = web
        window.center()
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        start()
    }

    private func createMenu() {
        let bar = NSMenu()
        func submenu(_ label: String) -> NSMenu {
            let menu = NSMenu(title: label)
            let item = bar.addItem(withTitle: label, action: nil, keyEquivalent: "")
            item.submenu = menu
            return menu
        }
        let app = submenu(title)
        app.addItem(withTitle: "关于 Amoo Desk 2", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: "")
        app.addItem(.separator())
        app.addItem(withTitle: "隐藏 Amoo Desk 2", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        app.addItem(withTitle: "退出 Amoo Desk 2", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        let edit = submenu("编辑")
        for (label, sel, key) in [("撤销", "undo:", "z"), ("重做", "redo:", "Z"), ("剪切", "cut:", "x"),
                                  ("复制", "copy:", "c"), ("粘贴", "paste:", "v"), ("全选", "selectAll:", "a")] {
            edit.addItem(withTitle: label, action: NSSelectorFromString(sel), keyEquivalent: key)
        }
        let view = submenu("显示")
        view.addItem(withTitle: "重新载入", action: #selector(reload), keyEquivalent: "r").target = self
        view.addItem(withTitle: "进入全屏幕", action: #selector(NSWindow.toggleFullScreen(_:)), keyEquivalent: "f")
            .keyEquivalentModifierMask = [.control, .command]
        let win = submenu("窗口")
        win.addItem(withTitle: "最小化", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        win.addItem(withTitle: "关闭窗口", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        NSApp.windowsMenu = win
        NSApp.mainMenu = bar
    }

    private func start() {
        guard let url = Bundle.main.url(forResource: "amoodesk", withExtension: nil) else {
            fail("找不到内置服务。请重新构建应用。")
            return
        }
        let proc = Process()
        let output = Pipe(), input = Pipe()
        proc.executableURL = url
        proc.currentDirectoryURL = FileManager.default.homeDirectoryForCurrentUser
        // Finder 启动应用时不会读取用户的交互式 shell 配置。
        var env = ProcessInfo.processInfo.environment
        let user = FileManager.default.homeDirectoryForCurrentUser.path
        let path = [user + "/.local/bin", "/opt/homebrew/bin", "/usr/local/bin",
                    user + "/Library/Android/sdk/platform-tools",
                    env["PATH"] ?? "/usr/bin:/bin:/usr/sbin:/sbin"]
        env["PATH"] = path.joined(separator: ":")
        proc.environment = env
        proc.standardOutput = output
        proc.standardInput = input
        proc.standardError = FileHandle.nullDevice
        proc.terminationHandler = { [weak self] _ in
            DispatchQueue.main.async {
                self?.fail("本机服务已停止，请重新打开 Amoo Desk 2。")
            }
        }
        child = proc
        stdinPipe = input
        do { try proc.run() }
        catch {
            fail("无法启动内置服务，请检查应用是否完整。")
            return
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + 25) { [weak self] in
            guard let self, self.home == nil else { return }
            self.fail("等待本机服务启动超时，请重新打开应用。")
        }
        // stdout 只解析首行，后续保持排空。URL 含本机临时凭证，不能写入日志。
        let reader = output.fileHandleForReading
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            var buf = Data()
            var announced = false
            while true {
                let chunk = reader.availableData
                if chunk.isEmpty { break }
                if announced { continue }
                buf.append(chunk)
                if let i = buf.firstIndex(of: 10), i <= 8192 {
                    let url = localURL(String(decoding: buf[..<i], as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines))
                    DispatchQueue.main.async { self?.ready(url) }
                } else if buf.count > 8192 {
                    DispatchQueue.main.async { self?.ready(nil) }
                } else { continue }
                announced = true
                buf.removeAll()
            }
        }
    }

    private func ready(_ url: URL?) {
        guard !closing, !reported else { return }
        guard let url else {
            fail("本机服务返回的地址无效，请重新构建应用。")
            return
        }
        home = url
        reload()
    }

    @objc private func reload() {
        if let home { web.load(URLRequest(url: home, cachePolicy: .reloadIgnoringLocalCacheData)) }
    }

    private func fail(_ reason: String) {
        guard !closing && !reported else { return }
        reported = true
        let alert = NSAlert()
        alert.messageText = "无法继续使用 Amoo Desk 2"
        alert.informativeText = reason
        alert.addButton(withTitle: "退出")
        alert.runModal()
        NSApp.terminate(nil)
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }

    func applicationWillTerminate(_ notification: Notification) {
        closing = true
        web?.configuration.userContentController.removeScriptMessageHandler(forName: "copyText")
        web?.configuration.userContentController.removeScriptMessageHandler(forName: "pending")
        NSApp.dockTile.badgeLabel = nil
        try? stdinPipe?.fileHandleForWriting.close()
        stdinPipe = nil
        guard let p = child else { return }
        // stdin EOF 让工作进程先取消正在运行的任务，超时再强制结束。
        for _ in 0..<25 where p.isRunning { Thread.sleep(forTimeInterval: 0.04) }
        if p.isRunning { p.terminate() }
        for _ in 0..<20 where p.isRunning { Thread.sleep(forTimeInterval: 0.025) }
        if p.isRunning { kill(p.processIdentifier, SIGKILL) }
    }

    private func trusted(_ url: URL?) -> Bool {
        guard let url, let home else { return false }
        return localURL(url.absoluteString) != nil && url.port == home.port
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        decisionHandler(trusted(action.request.url) && action.targetFrame?.isMainFrame == true ? .allow : .cancel)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation nav: WKNavigation!, withError error: Error) {
        let err = error as NSError
        if err.code == NSURLErrorCancelled || (err.domain == "WebKitErrorDomain" && err.code == 102) { return }
        fail("无法连接本机服务，请重新打开应用。")
    }
    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) { reload() }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.frameInfo.isMainFrame, trusted(message.webView?.url) else { return }
        if message.name == "pending", let count = message.body as? Int {
            NSApp.dockTile.badgeLabel = count > 0 ? (count > 99 ? "99+" : String(count)) : nil
            return
        }
        guard message.name == "copyText",
              let text = message.body as? String, text.utf8.count <= 2_000_000 else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    func webView(_ view: WKWebView, runJavaScriptConfirmPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo,
                 completionHandler: @escaping (Bool) -> Void) {
        guard frame.isMainFrame && trusted(view.url) else { completionHandler(false); return }
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.addButton(withTitle: "确认")
        alert.addButton(withTitle: "取消")
        alert.beginSheetModal(for: window) { completionHandler($0 == .alertFirstButtonReturn) }
    }

    func webView(_ view: WKWebView, runJavaScriptAlertPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo,
                 completionHandler: @escaping () -> Void) {
        guard frame.isMainFrame && trusted(view.url) else { completionHandler(); return }
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.addButton(withTitle: "知道了")
        alert.beginSheetModal(for: window) { _ in completionHandler() }
    }
}

@main struct Main {
    @MainActor static func main() {
        let app = NSApplication.shared
        let delegate = Desk()
        app.setActivationPolicy(.regular)
        app.delegate = delegate
        withExtendedLifetime(delegate) { app.run() }
    }
}
