import Testing

@testable import ReleasePlaneMac

@Suite("Bundled daemon environment")
@MainActor
struct DaemonSupervisorTests {
  @Test("Versioned toolchains are not injected without explicit configuration")
  func doesNotInjectVersionedToolchains() {
    let environment = DaemonSupervisor().daemonEnvironment(
      inherited: ["PATH": "/opt/homebrew/bin:/usr/bin:/bin"]
    )

    guard let path = environment["PATH"]?.split(separator: ":").map(String.init) else {
      Issue.record("Daemon PATH was not set")
      return
    }

    #expect(path.first == "/opt/homebrew/bin")
    #expect(!path.contains("/opt/homebrew/opt/node@20/bin"))
    #expect(path.filter { $0 == "/opt/homebrew/bin" }.count == 1)
  }

  @Test("Explicit tool paths retain priority and are deduplicated")
  func retainsAndDeduplicatesConfiguredToolPaths() {
    let environment = DaemonSupervisor().daemonEnvironment(
      inherited: [
        "RELEASEPLANE_TOOL_PATH": "/custom/node/bin:/opt/homebrew/bin:/custom/node/bin",
        "PATH": "/opt/homebrew/bin:/usr/bin:/bin",
      ]
    )

    guard let path = environment["PATH"]?.split(separator: ":").map(String.init) else {
      Issue.record("Daemon PATH was not set")
      return
    }

    #expect(path.prefix(3) == [
      "/custom/node/bin",
      "/opt/homebrew/bin",
      "/opt/homebrew/sbin",
    ])
    #expect(path.filter { $0 == "/custom/node/bin" }.count == 1)
    #expect(path.filter { $0 == "/opt/homebrew/bin" }.count == 1)
  }
}
