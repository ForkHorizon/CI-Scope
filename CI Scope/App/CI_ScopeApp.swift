import AppKit
import SwiftUI

@main
struct CI_ScopeApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate

    init() { NothingTheme.registerFonts() }

    var body: some Scene {
        WindowGroup {
            ContentView()
                .nothingRoot()
        }
    }
}

/// The app does not own the agent: quitting it leaves the agent and any running
/// gate jobs alone. A crash or force-quit is just as safe, because no cleanup is
/// performed from the app lifecycle callback.
final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        // Hard crashes (force-unwrap, trap) aren't catchable in-process — macOS's
        // crash reporter already covers those in ~/Library/Logs/DiagnosticReports.
        // This only catches the one class Cocoa lets you intercept.
        NSSetUncaughtExceptionHandler { exception in
            AppLogger.shared.crash(
                "process.crash",
                "Uncaught exception: \(exception.name.rawValue) — \(exception.reason ?? "no reason")",
                context: ["callStack": exception.callStackSymbols.joined(separator: "\n")]
            )
        }
        AppLogger.shared.info(
            "app.launch", "CI Scope launched", context: ["pid": ProcessInfo.processInfo.processIdentifier]
        )
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        AppLogger.shared.info("app.quit", "CI Scope quitting")
        return .terminateNow
    }
}
