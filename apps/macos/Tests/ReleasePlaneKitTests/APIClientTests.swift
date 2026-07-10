import Foundation
import Testing

@testable import ReleasePlaneKit

@Suite("ReleasePlane API client")
struct APIClientTests {
  @Test("Decodes health, project, and run envelopes")
  func decodesReadEndpoints() async throws {
    let transport = RecordingTransport { request in
      switch request.url?.path {
      case "/v1/health":
        return .json(
          #"{"status":"ok","version":"0.1.0","time":"2026-07-09T15:00:00Z"}"#
        )
      case "/v1/projects":
        return .json(
          #"{"projects":[{"id":"portal","name":"Portal","path":"/work/portal","defaultBranch":"main","environments":["staging","production"],"forge":"github","approved":true,"manifestDigest":"abcdef1234567890","createdAt":"2026-07-09T14:00:00Z","updatedAt":"2026-07-09T14:30:00Z"}]}"#
        )
      case "/v1/runs":
        return .json(
          #"{"runs":[{"id":"run-1","projectId":"portal","intent":"validate","status":"testing","branch":"feature/menu","environment":"local","repairBranch":"releaseplane/repairs/run-1","createdAt":"2026-07-09T14:45:00.123Z","startedAt":"2026-07-09T14:45:01Z","steps":[{"id":"review","name":"Codex review","status":"succeeded","review":{"summary":"Clean after repair.","findings":[]},"reviews":[{"summary":"One issue found.","findings":[{"severity":"high","title":"Race condition","body":"The shared map needs a lock.","file":"internal/cache.go","line":42,"confidence":0.98,"blocking":true}]},{"summary":"Clean after repair.","findings":[]}]},{"id":"tests","name":"Tests","status":"interrupted","exitCode":130,"error":"test process interrupted","output":"suite A passed\nsuite B interrupted"}]}]}"#
        )
      default:
        return .json(#"{"error":"not found"}"#, statusCode: 404)
      }
    }
    let client = makeClient(transport: transport)

    async let health = client.health()
    async let projects = client.projects()
    async let runs = client.runs()
    let snapshot = try await (health, projects, runs)

    #expect(snapshot.0.status == "ok")
    #expect(snapshot.0.version == "0.1.0")
    #expect(snapshot.1.count == 1)
    #expect(snapshot.1.first?.defaultBranch == "main")
    #expect(snapshot.1.first?.environments == ["staging", "production"])
    #expect(snapshot.1.first?.approved == true)
    #expect(snapshot.2.first?.intent == .validate)
    #expect(snapshot.2.first?.status.rawValue == "testing")
    #expect(snapshot.2.first?.status.isActive == true)
    #expect(snapshot.2.first?.steps.first?.status.rawValue == "succeeded")
    let review = snapshot.2.first?.steps.first?.review
    #expect(review?.summary == "Clean after repair.")
    #expect(snapshot.2.first?.steps.first?.reviewHistory.count == 2)
    #expect(snapshot.2.first?.steps.first?.reviewHistory.first?.blockingCount == 1)
    #expect(snapshot.2.first?.steps.first?.reviewHistory.first?.findings.first?.file == "internal/cache.go")
    #expect(snapshot.2.first?.repairBranch == "releaseplane/repairs/run-1")
    #expect(snapshot.2.first?.steps.last?.status.isFailure == true)
    #expect(snapshot.2.first?.steps.last?.error == "test process interrupted")
    #expect(snapshot.2.first?.steps.last?.output == "suite A passed\nsuite B interrupted")
  }

  @Test("Decodes run lineage and deployment receipts")
  func decodesReleaseEvidence() async throws {
    let transport = RecordingTransport { _ in
      .json(
        #"{"runs":[{"id":"run-proof","projectId":"portal","intent":"ship","status":"succeeded","branch":"feature/release","environment":"production","createdAt":"2026-07-09T14:45:00Z","finishedAt":"2026-07-09T14:50:00Z","steps":[],"baseSha":"base-123","headSha":"head-456","testedTreeSha":"tree-789","artifactDigest":"source-tree:tree-789","mergeSha":"merge-012","deploymentReceipts":[{"id":"deployment-1","runId":"run-proof","environment":"production","adapter":"command","status":"succeeded","baseSha":"base-123","headSha":"head-456","testedTreeSha":"tree-789","artifactDigest":"source-tree:tree-789","mergeSha":"merge-012","deployedSha":"deploy-345","verified":true,"payload":{"source":"local-control-plane","attemptId":"attempt-1"},"createdAt":"2026-07-09T14:49:00Z","verifiedAt":"2026-07-09T14:50:00Z"}]}]}"#
      )
    }
    let client = makeClient(transport: transport)

    let runs = try await client.runs()

    let run = try #require(runs.first)
    #expect(run.baseSha == "base-123")
    #expect(run.headSha == "head-456")
    #expect(run.testedTreeSha == "tree-789")
    #expect(run.artifactDigest == "source-tree:tree-789")
    #expect(run.mergeSha == "merge-012")

    let receipt = try #require(run.deploymentReceipts.first)
    #expect(receipt.id == "deployment-1")
    #expect(receipt.runId == run.id)
    #expect(receipt.adapter == "command")
    #expect(receipt.status == .succeeded)
    #expect(receipt.deployedSha == "deploy-345")
    #expect(receipt.verified)
    #expect(
      receipt.payload
        == .object([
          "attemptId": .string("attempt-1"),
          "source": .string("local-control-plane"),
        ]))
    #expect(receipt.verifiedAt != nil)
  }

  @Test("POST run sends the documented camel-case request and bearer token")
  func createsRun() async throws {
    let transport = RecordingTransport { _ in
      .json(
        #"{"id":"run-2","projectId":"portal","intent":"ship","status":"queued","branch":"feature/release","environment":"production","createdAt":"2026-07-09T15:00:00Z","steps":[]}"#,
        statusCode: 202
      )
    }
    let client = makeClient(transport: transport)

    let run = try await client.createRun(
      CreateRunRequest(
        projectId: "portal",
        intent: .ship,
        branch: "feature/release",
        environment: "production"
      )
    )

    #expect(run.id == "run-2")
    #expect(run.status == .queued)

    let requests = await transport.recordedRequests()
    #expect(requests.count == 1)
    let request = try #require(requests.first)
    #expect(request.httpMethod == "POST")
    #expect(request.url?.path == "/v1/runs")
    #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer test-token")

    let body = try #require(request.httpBody)
    let object = try #require(
      JSONSerialization.jsonObject(with: body) as? [String: String]
    )
    #expect(object["projectId"] == "portal")
    #expect(object["intent"] == "ship")
    #expect(object["branch"] == "feature/release")
    #expect(object["environment"] == "production")
    #expect(object["project_id"] == nil)
  }

  @Test("Discovers the API token with explicit, data-directory, then home precedence")
  func discoversTokenWithDocumentedPrecedence() throws {
    let root = isolatedTemporaryDirectory()
    let home = root.appendingPathComponent("home", isDirectory: true)
    let dataDirectory = root.appendingPathComponent("data", isDirectory: true)
    let homeTokenDirectory = home.appendingPathComponent(".releaseplane", isDirectory: true)
    try FileManager.default.createDirectory(
      at: homeTokenDirectory,
      withIntermediateDirectories: true
    )
    try FileManager.default.createDirectory(
      at: dataDirectory,
      withIntermediateDirectories: true
    )
    defer { try? FileManager.default.removeItem(at: root) }

    try Data("home-token\n".utf8).write(
      to: homeTokenDirectory.appendingPathComponent("api-token")
    )
    try Data("data-token\n".utf8).write(
      to: dataDirectory.appendingPathComponent("api-token")
    )

    let explicit = ReleasePlaneClientConfiguration.fromEnvironment(
      [
        "RELEASEPLANE_API_TOKEN": "  explicit-token\n",
        "RELEASEPLANE_DATA_DIR": dataDirectory.path,
      ],
      homeDirectory: home
    )
    #expect(explicit.bearerToken == "explicit-token")

    let discoveredFromDataDirectory = ReleasePlaneClientConfiguration.fromEnvironment(
      ["RELEASEPLANE_DATA_DIR": dataDirectory.path],
      homeDirectory: home
    )
    #expect(discoveredFromDataDirectory.bearerToken == "data-token")

    let discoveredFromHome = ReleasePlaneClientConfiguration.fromEnvironment(
      [:],
      homeDirectory: home
    )
    #expect(discoveredFromHome.bearerToken == "home-token")
  }

  @Test("An empty data-directory token falls back to the home token")
  func ignoresEmptyDiscoveredToken() throws {
    let root = isolatedTemporaryDirectory()
    let home = root.appendingPathComponent("home", isDirectory: true)
    let dataDirectory = root.appendingPathComponent("data", isDirectory: true)
    let homeTokenDirectory = home.appendingPathComponent(".releaseplane", isDirectory: true)
    try FileManager.default.createDirectory(
      at: homeTokenDirectory,
      withIntermediateDirectories: true
    )
    try FileManager.default.createDirectory(
      at: dataDirectory,
      withIntermediateDirectories: true
    )
    defer { try? FileManager.default.removeItem(at: root) }

    try Data(" \n".utf8).write(to: dataDirectory.appendingPathComponent("api-token"))
    try Data("home-fallback\n".utf8).write(
      to: homeTokenDirectory.appendingPathComponent("api-token")
    )

    let configuration = ReleasePlaneClientConfiguration.fromEnvironment(
      ["RELEASEPLANE_DATA_DIR": dataDirectory.path],
      homeDirectory: home
    )

    #expect(configuration.bearerToken == "home-fallback")
  }

  @Test("A client discovers a token created after the client launches")
  func discoversTokenLazily() async throws {
    let root = isolatedTemporaryDirectory()
    let home = root.appendingPathComponent("home", isDirectory: true)
    defer { try? FileManager.default.removeItem(at: root) }

    let configuration = ReleasePlaneClientConfiguration.fromEnvironment(
      [:],
      homeDirectory: home
    )
    #expect(configuration.bearerToken == nil)

    let transport = RecordingTransport { _ in
      .json(#"{"status":"ok","version":"0.1.0","time":"2026-07-09T15:00:00Z"}"#)
    }
    let client = ReleasePlaneClient(configuration: configuration, transport: transport)
    _ = try await client.health()

    let tokenDirectory = home.appendingPathComponent(".releaseplane", isDirectory: true)
    try FileManager.default.createDirectory(
      at: tokenDirectory,
      withIntermediateDirectories: true
    )
    try Data("late-token\n".utf8).write(
      to: tokenDirectory.appendingPathComponent("api-token")
    )

    #expect(configuration.bearerToken == "late-token")
    _ = try await client.health()

    let requests = await transport.recordedRequests()
    #expect(requests.count == 2)
    #expect(requests[0].value(forHTTPHeaderField: "Authorization") == nil)
    #expect(requests[1].value(forHTTPHeaderField: "Authorization") == "Bearer late-token")
  }

  @Test("POST project sends path, local profile, and approval")
  func registersProject() async throws {
    let transport = RecordingTransport { _ in
      .json(
        #"{"id":"new-project","name":"New Project","path":"/work/new-project","defaultBranch":"main","forge":"github","approved":true,"manifestDigest":"digest-new","manifestSource":"local-profile","profilePath":"/profiles/new-project.yaml","createdAt":"2026-07-09T15:00:00Z","updatedAt":"2026-07-09T15:00:00Z"}"#,
        statusCode: 201
      )
    }
    let client = makeClient(transport: transport)

    let project = try await client.registerProject(
      RegisterProjectRequest(
        path: "/work/new-project",
        profilePath: "/profiles/new-project.yaml",
        approve: true
      )
    )

    #expect(project.id == "new-project")
    #expect(project.approved)
    #expect(project.environments.isEmpty)
    #expect(project.manifestSource == "local-profile")
    #expect(project.profilePath == "/profiles/new-project.yaml")

    let requests = await transport.recordedRequests()
    let request = try #require(requests.first)
    #expect(requests.count == 1)
    #expect(request.httpMethod == "POST")
    #expect(request.url?.path == "/v1/projects")
    #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer test-token")
    #expect(request.value(forHTTPHeaderField: "Content-Type") == "application/json")

    let body = try #require(request.httpBody)
    let object = try #require(
      JSONSerialization.jsonObject(with: body) as? [String: Any]
    )
    #expect(object.count == 3)
    #expect(object["path"] as? String == "/work/new-project")
    #expect(object["profilePath"] as? String == "/profiles/new-project.yaml")
    #expect(object["approve"] as? Bool == true)
  }

  @Test("GET approvals decodes the envelope and arbitrary payload")
  func listsApprovals() async throws {
    let transport = RecordingTransport { _ in
      .json(
        #"{"approvals":[{"id":"approval-1","runId":"run-7","stepId":"deploy","environment":"production","status":"pending","requestedAt":"2026-07-09T15:00:00Z","payload":{"target":"web","pullRequestUrl":"https://github.com/example/repo/pull/7","checks":["tests","review"],"force":false,"attempt":2}}]}"#
      )
    }
    let client = makeClient(transport: transport)

    let approvals = try await client.approvals()

    let approval = try #require(approvals.first)
    #expect(approvals.count == 1)
    #expect(approval.id == "approval-1")
    #expect(approval.runId == "run-7")
    #expect(approval.status == .pending)
    #expect(approval.payload["target"] == .string("web"))
    #expect(approval.payload["checks"] == .array([.string("tests"), .string("review")]))
    #expect(approval.payload["force"] == .bool(false))
    #expect(approval.payload["attempt"] == .number(2))
    #expect(approval.payloadString("pullRequestUrl") == "https://github.com/example/repo/pull/7")

    let requests = await transport.recordedRequests()
    let request = try #require(requests.first)
    #expect(requests.count == 1)
    #expect(request.httpMethod == "GET")
    #expect(request.url?.path == "/v1/approvals")
  }

  @Test("POST approval decision sends the documented actor and comment")
  func resolvesApproval() async throws {
    let transport = RecordingTransport { _ in
      .json(
        #"{"id":"approval-1","runId":"run-7","stepId":"deploy","environment":"production","status":"rejected","requestedAt":"2026-07-09T15:00:00Z","resolvedAt":"2026-07-09T15:02:00Z","resolvedBy":"mac-app","comment":"Hold deployment","payload":{}}"#
      )
    }
    let client = makeClient(transport: transport)

    let approval = try await client.resolveApproval(
      id: "approval-1",
      decision: ApprovalDecisionRequest(
        approved: false,
        actor: "mac-app",
        comment: "Hold deployment"
      )
    )

    #expect(approval.status == .rejected)
    #expect(approval.resolvedBy == "mac-app")

    let requests = await transport.recordedRequests()
    let request = try #require(requests.first)
    #expect(requests.count == 1)
    #expect(request.httpMethod == "POST")
    #expect(request.url?.path == "/v1/approvals/approval-1")
    #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer test-token")

    let body = try #require(request.httpBody)
    let object = try #require(
      JSONSerialization.jsonObject(with: body) as? [String: Any]
    )
    #expect(object.count == 3)
    #expect(object["approved"] as? Bool == false)
    #expect(object["actor"] as? String == "mac-app")
    #expect(object["comment"] as? String == "Hold deployment")
  }

  @Test("Non-success responses preserve daemon errors")
  func surfacesHTTPError() async throws {
    let transport = RecordingTransport { _ in
      .json(#"{"error":"project is not approved"}"#, statusCode: 403)
    }
    let client = makeClient(transport: transport)

    do {
      _ = try await client.runs()
      Issue.record("Expected the request to fail")
    } catch let error as ReleasePlaneAPIError {
      guard case .httpStatus(let code, let message) = error else {
        Issue.record("Expected an HTTP status error")
        return
      }
      #expect(code == 403)
      #expect(message == "project is not approved")
    }
  }

  private func makeClient(transport: RecordingTransport) -> ReleasePlaneClient {
    ReleasePlaneClient(
      configuration: ReleasePlaneClientConfiguration(
        baseURL: URL(string: "http://127.0.0.1:7443")!,
        bearerToken: "test-token"
      ),
      transport: transport
    )
  }

  private func isolatedTemporaryDirectory() -> URL {
    let base: URL
    if let path = ProcessInfo.processInfo.environment["TMPDIR"], !path.isEmpty {
      base = URL(fileURLWithPath: path, isDirectory: true)
    } else {
      base = FileManager.default.temporaryDirectory
    }
    return base.appendingPathComponent(UUID().uuidString, isDirectory: true)
  }
}

private actor RecordingTransport: HTTPTransport {
  typealias Handler = @Sendable (URLRequest) throws -> HTTPTransportResponse

  private let handler: Handler
  private var requests: [URLRequest] = []

  init(handler: @escaping Handler) {
    self.handler = handler
  }

  func send(_ request: URLRequest) async throws -> HTTPTransportResponse {
    requests.append(request)
    return try handler(request)
  }

  func recordedRequests() -> [URLRequest] {
    requests
  }
}

extension HTTPTransportResponse {
  fileprivate static func json(_ value: String, statusCode: Int = 200) -> HTTPTransportResponse {
    HTTPTransportResponse(data: Data(value.utf8), statusCode: statusCode)
  }
}
