import Foundation

public enum BundleSwapError: Error, Equatable, CustomStringConvertible {
    case installLocationNotWritable(String)
    case currentMoveFailed(String)
    case stagedMoveFailed(String)

    public var description: String {
        switch self {
        case .installLocationNotWritable(let parent):
            return "An administrator must update Spacewave (cannot write to \(parent)). Download the latest release at https://spacewave.app/download."
        case .currentMoveFailed(let msg):
            return msg
        case .stagedMoveFailed(let msg):
            return msg
        }
    }
}

public func verifyInstallParentWritable(
    fileManager: FileManager = .default,
    currentPath: String
) throws {
    let parent = (currentPath as NSString).deletingLastPathComponent
    guard fileManager.isWritableFile(atPath: parent) else {
        throw BundleSwapError.installLocationNotWritable(parent)
    }
}

public func performBundleSwap(
    fileManager: FileManager = .default,
    currentPath: String,
    stagedPath: String
) throws {
    try verifyInstallParentWritable(fileManager: fileManager, currentPath: currentPath)

    let backupPath = currentPath + ".old"
    try? fileManager.removeItem(atPath: backupPath)

    do {
        try fileManager.moveItem(atPath: currentPath, toPath: backupPath)
    } catch {
        throw BundleSwapError.currentMoveFailed(
            "move \(currentPath) -> \(backupPath): \(error)"
        )
    }

    do {
        try fileManager.moveItem(atPath: stagedPath, toPath: currentPath)
    } catch {
        do {
            try fileManager.moveItem(atPath: backupPath, toPath: currentPath)
        } catch let restoreError {
            throw BundleSwapError.stagedMoveFailed(
                "move \(stagedPath) -> \(currentPath): \(error); restore also failed: \(restoreError)"
            )
        }
        throw BundleSwapError.stagedMoveFailed(
            "move \(stagedPath) -> \(currentPath): \(error); restored backup"
        )
    }

    try? fileManager.removeItem(atPath: backupPath)
}
