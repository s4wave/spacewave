import Cocoa
import SpacewaveUpdateSupport

// UpdateManager handles entrypoint self-update: wait for PID exit,
// swap .app bundles in a user-writable directory, relaunch.
class UpdateManager {
    let currentPath: String
    let stagedPath: String
    let pid: Int32

    init(currentPath: String, stagedPath: String, pid: Int32) {
        self.currentPath = currentPath
        self.stagedPath = stagedPath
        self.pid = pid
    }

    func execute() throws {
        waitForProcessExit(pid)

        try performBundleSwap(
            fileManager: FileManager.default,
            currentPath: currentPath,
            stagedPath: stagedPath
        )

        relaunch()
    }

    // relaunch opens the swapped bundle and waits for Launch Services to
    // answer, because the helper process exits as soon as execute returns.
    private func relaunch() {
        let done = DispatchSemaphore(value: 0)
        let url = URL(fileURLWithPath: currentPath)
        NSWorkspace.shared.openApplication(at: url, configuration: NSWorkspace.OpenConfiguration()) { _, error in
            if let error = error {
                fputs("relaunch error: \(error)\n", stderr)
            }
            done.signal()
        }
        if done.wait(timeout: .now() + 30) == .timedOut {
            fputs("relaunch error: timed out waiting for launch\n", stderr)
        }
    }

    private func waitForProcessExit(_ pid: Int32) {
        // Poll for process exit. Short-lived helper, polling is acceptable here.
        while kill(pid, 0) == 0 {
            usleep(100_000) // 100ms
        }
    }
}
