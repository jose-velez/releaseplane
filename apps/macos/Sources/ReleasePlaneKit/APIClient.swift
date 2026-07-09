import Foundation

public struct ReleasePlaneClientConfiguration: Equatable, Sendable {
  public var baseURL: URL
  private let configuredBearerToken: String?
  private let tokenFileURLs: [URL]

  public var bearerToken: String? {
    if let configuredBearerToken {
      return configuredBearerToken
    }
    return Self.token(fromFiles: tokenFileURLs)
  }

  public init(baseURL: URL, bearerToken: String? = nil) {
    self.baseURL = baseURL
    configuredBearerToken = Self.normalizedToken(bearerToken)
    tokenFileURLs = []
  }

  private init(
    baseURL: URL,
    configuredBearerToken: String?,
    tokenFileURLs: [URL]
  ) {
    self.baseURL = baseURL
    self.configuredBearerToken = configuredBearerToken
    self.tokenFileURLs = tokenFileURLs
  }

  public static func fromEnvironment(
    _ environment: [String: String] = ProcessInfo.processInfo.environment,
    homeDirectory: URL = FileManager.default.homeDirectoryForCurrentUser
  ) -> ReleasePlaneClientConfiguration {
    let urlString = environment["RELEASEPLANE_API_URL"] ?? "http://127.0.0.1:7443"
    let baseURL = URL(string: urlString) ?? URL(string: "http://127.0.0.1:7443")!
    let configuredBearerToken = normalizedToken(environment["RELEASEPLANE_API_TOKEN"])
    return ReleasePlaneClientConfiguration(
      baseURL: baseURL,
      configuredBearerToken: configuredBearerToken,
      tokenFileURLs: tokenFileURLs(from: environment, homeDirectory: homeDirectory)
    )
  }

  private static func tokenFileURLs(
    from environment: [String: String],
    homeDirectory: URL
  ) -> [URL] {
    var tokenFiles: [URL] = []
    if let dataDirectory = environment["RELEASEPLANE_DATA_DIR"], !dataDirectory.isEmpty {
      tokenFiles.append(
        URL(fileURLWithPath: dataDirectory, isDirectory: true)
          .appendingPathComponent("api-token", isDirectory: false)
      )
    }
    tokenFiles.append(
      homeDirectory
        .appendingPathComponent(".releaseplane", isDirectory: true)
        .appendingPathComponent("api-token", isDirectory: false)
    )
    return tokenFiles
  }

  private static func token(fromFiles tokenFiles: [URL]) -> String? {
    for tokenFile in tokenFiles {
      guard let contents = try? String(contentsOf: tokenFile, encoding: .utf8) else {
        continue
      }
      if let token = normalizedToken(contents) {
        return token
      }
    }
    return nil
  }

  private static func normalizedToken(_ token: String?) -> String? {
    guard let token else { return nil }
    let normalized = token.trimmingCharacters(in: .whitespacesAndNewlines)
    return normalized.isEmpty ? nil : normalized
  }
}

public struct HTTPTransportResponse: Equatable, Sendable {
  public let data: Data
  public let statusCode: Int

  public init(data: Data, statusCode: Int) {
    self.data = data
    self.statusCode = statusCode
  }
}

public protocol HTTPTransport: Sendable {
  func send(_ request: URLRequest) async throws -> HTTPTransportResponse
}

public struct URLSessionTransport: HTTPTransport {
  private let session: URLSession

  public init(session: URLSession = .shared) {
    self.session = session
  }

  public func send(_ request: URLRequest) async throws -> HTTPTransportResponse {
    let (data, response) = try await session.data(for: request)
    guard let response = response as? HTTPURLResponse else {
      throw ReleasePlaneAPIError.invalidResponse
    }
    return HTTPTransportResponse(data: data, statusCode: response.statusCode)
  }
}

public protocol ReleasePlaneServing: Sendable {
  func health() async throws -> DaemonHealth
  func projects() async throws -> [Project]
  func registerProject(_ request: RegisterProjectRequest) async throws -> Project
  func runs() async throws -> [ReleaseRun]
  func createRun(_ request: CreateRunRequest) async throws -> ReleaseRun
  func approvals() async throws -> [Approval]
  func resolveApproval(
    id: String,
    decision: ApprovalDecisionRequest
  ) async throws -> Approval
}

public enum ReleasePlaneAPIError: Error, LocalizedError, Sendable {
  case invalidResponse
  case httpStatus(Int, message: String?)
  case invalidPayload(String)

  public var errorDescription: String? {
    switch self {
    case .invalidResponse:
      "The daemon returned an invalid response."
    case .httpStatus(let code, let message):
      message.map { "Daemon request failed (HTTP \(code)): \($0)" }
        ?? "Daemon request failed with HTTP \(code)."
    case .invalidPayload(let message):
      "The daemon returned data the app could not read: \(message)"
    }
  }
}

public struct ReleasePlaneClient: ReleasePlaneServing, Sendable {
  private let configuration: ReleasePlaneClientConfiguration
  private let transport: any HTTPTransport

  public init(
    configuration: ReleasePlaneClientConfiguration = .fromEnvironment(),
    transport: any HTTPTransport = URLSessionTransport()
  ) {
    self.configuration = configuration
    self.transport = transport
  }

  public func health() async throws -> DaemonHealth {
    try await get("v1/health", as: DaemonHealth.self)
  }

  public func projects() async throws -> [Project] {
    try await get("v1/projects", as: ProjectListResponse.self).projects
  }

  public func registerProject(_ request: RegisterProjectRequest) async throws -> Project {
    try await post("v1/projects", body: request, as: Project.self)
  }

  public func runs() async throws -> [ReleaseRun] {
    try await get("v1/runs", as: RunListResponse.self).runs
  }

  public func createRun(_ request: CreateRunRequest) async throws -> ReleaseRun {
    try await post("v1/runs", body: request, as: ReleaseRun.self)
  }

  public func approvals() async throws -> [Approval] {
    try await get("v1/approvals", as: ApprovalListResponse.self).approvals
  }

  public func resolveApproval(
    id: String,
    decision: ApprovalDecisionRequest
  ) async throws -> Approval {
    try await post("v1/approvals/\(id)", body: decision, as: Approval.self)
  }

  private func get<Response: Decodable & Sendable>(
    _ path: String,
    as type: Response.Type
  ) async throws -> Response {
    try await perform(makeRequest(path: path, method: "GET"), as: type)
  }

  private func post<Body: Encodable & Sendable, Response: Decodable & Sendable>(
    _ path: String,
    body: Body,
    as type: Response.Type
  ) async throws -> Response {
    var request = makeRequest(path: path, method: "POST")
    request.setValue("application/json", forHTTPHeaderField: "Content-Type")
    do {
      request.httpBody = try JSONEncoder().encode(body)
    } catch {
      throw ReleasePlaneAPIError.invalidPayload(error.localizedDescription)
    }
    return try await perform(request, as: type)
  }

  private func makeRequest(path: String, method: String) -> URLRequest {
    let url = configuration.baseURL.appendingPathComponent(path)
    var request = URLRequest(url: url)
    request.httpMethod = method
    request.timeoutInterval = 15
    request.setValue("application/json", forHTTPHeaderField: "Accept")
    if let token = configuration.bearerToken {
      request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
    }
    return request
  }

  private func perform<Response: Decodable & Sendable>(
    _ request: URLRequest,
    as type: Response.Type
  ) async throws -> Response {
    let response = try await transport.send(request)
    guard (200..<300).contains(response.statusCode) else {
      let message = Self.errorMessage(from: response.data)
      throw ReleasePlaneAPIError.httpStatus(response.statusCode, message: message)
    }

    do {
      return try Self.decoder().decode(type, from: response.data)
    } catch {
      throw ReleasePlaneAPIError.invalidPayload(error.localizedDescription)
    }
  }

  private static func decoder() -> JSONDecoder {
    let decoder = JSONDecoder()
    decoder.dateDecodingStrategy = .custom { decoder in
      let container = try decoder.singleValueContainer()
      if let seconds = try? container.decode(Double.self) {
        return Date(timeIntervalSince1970: seconds)
      }

      let value = try container.decode(String.self)
      let fractional = ISO8601DateFormatter()
      fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
      if let date = fractional.date(from: value) {
        return date
      }

      let standard = ISO8601DateFormatter()
      standard.formatOptions = [.withInternetDateTime]
      if let date = standard.date(from: value) {
        return date
      }

      throw DecodingError.dataCorruptedError(
        in: container,
        debugDescription: "Expected an RFC3339 timestamp, got \(value)"
      )
    }
    return decoder
  }

  private static func errorMessage(from data: Data) -> String? {
    guard !data.isEmpty else { return nil }
    if let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
      let message = object["error"] as? String ?? object["message"] as? String
    {
      return message
    }
    return String(data: data, encoding: .utf8)
  }
}
