import Foundation

@MainActor
final class DaemonSupervisor {
  private var didAttemptStart = false
  private var process: Process?
  private var logHandle: FileHandle?

  func startBundledDaemonIfAvailable(
    bundle: Bundle = .main,
    homeDirectory: URL = FileManager.default.homeDirectoryForCurrentUser,
    fileManager: FileManager = .default
  ) {
    guard !didAttemptStart else { return }
    didAttemptStart = true

    guard let resourcesDirectory = bundle.resourceURL else { return }
    let executableURL = resourcesDirectory.appendingPathComponent(
      "releaseplane",
      isDirectory: false
    )

    var isDirectory: ObjCBool = false
    guard
      fileManager.fileExists(atPath: executableURL.path, isDirectory: &isDirectory),
      !isDirectory.boolValue,
      fileManager.isExecutableFile(atPath: executableURL.path)
    else {
      return
    }

    let dataDirectory = homeDirectory.appendingPathComponent(
      ".releaseplane",
      isDirectory: true
    )
    let logURL = dataDirectory.appendingPathComponent("daemon.log", isDirectory: false)

    do {
      try fileManager.createDirectory(
        at: dataDirectory,
        withIntermediateDirectories: true,
        attributes: [.posixPermissions: 0o700]
      )
      if !fileManager.fileExists(atPath: logURL.path) {
        guard
          fileManager.createFile(
            atPath: logURL.path,
            contents: nil,
            attributes: [.posixPermissions: 0o600]
          )
        else {
          return
        }
      }

      let logHandle = try FileHandle(forWritingTo: logURL)
      try logHandle.seekToEnd()
      try writeLogLine(
        "Starting bundled daemon at \(executableURL.path)",
        to: logHandle
      )

      let process = Process()
      process.executableURL = executableURL
      process.arguments = ["daemon"]
      process.currentDirectoryURL = homeDirectory
      process.environment = daemonEnvironment()
      process.standardInput = FileHandle.nullDevice
      process.standardOutput = logHandle
      process.standardError = logHandle

      do {
        try process.run()
        self.process = process
        self.logHandle = logHandle
      } catch {
        try? writeLogLine("Unable to start bundled daemon: \(error)", to: logHandle)
        try? logHandle.close()
      }
    } catch {
      // The app remains usable with an externally managed daemon. Startup and
      // logging failures must never prevent the menu-bar client from opening.
    }
  }

  private func writeLogLine(_ message: String, to handle: FileHandle) throws {
    let timestamp = ISO8601DateFormatter().string(from: Date())
    try handle.write(contentsOf: Data("[\(timestamp)] \(message)\n".utf8))
  }

  private func daemonEnvironment(
    inherited: [String: String] = ProcessInfo.processInfo.environment
  ) -> [String: String] {
    var environment = inherited
    let configured = inherited["RELEASEPLANE_TOOL_PATH"]?
      .split(separator: ":")
      .map(String.init) ?? []
    let existing = inherited["PATH"]?
      .split(separator: ":")
      .map(String.init) ?? []
    let common = [
      "/opt/homebrew/bin", "/opt/homebrew/sbin",
      "/usr/local/bin", "/usr/local/sbin",
      "/usr/bin", "/bin", "/usr/sbin", "/sbin",
    ]
    var seen = Set<String>()
    let path = (configured + common + existing).filter { candidate in
      guard candidate.hasPrefix("/"), !seen.contains(candidate) else { return false }
      seen.insert(candidate)
      return true
    }
    environment["PATH"] = path.joined(separator: ":")
    return environment
  }
}
