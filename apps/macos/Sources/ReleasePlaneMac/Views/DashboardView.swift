import ReleasePlaneKit
import SwiftUI

struct DashboardView: View {
  let model: ReleasePlaneModel
  let presentation: PresentationSettings

  var body: some View {
    VStack(spacing: 0) {
      dashboardHeader
      Divider()

      if let error = model.lastError, model.isOnline {
        actionErrorCallout(error)
          .padding(.horizontal, 24)
          .padding(.top, 14)
      }

      if model.hasLoaded, !model.isOnline, model.projects.isEmpty, model.runs.isEmpty {
        ContentUnavailableView(
          "ReleasePlane daemon is offline",
          systemImage: "bolt.slash",
          description: Text(model.lastError ?? "Start the daemon and try again.")
        )
        .frame(maxWidth: .infinity, maxHeight: .infinity)
      } else {
        ScrollView {
          LazyVStack(alignment: .leading, spacing: 24) {
            if !model.pendingApprovals.isEmpty {
              pendingApprovals
            }
            projects
            recentRuns
          }
          .padding(24)
        }
      }
    }
    .frame(minWidth: 720, minHeight: 520)
    .task {
      model.startPolling()
    }
  }

  private var dashboardHeader: some View {
    HStack(spacing: 14) {
      VStack(alignment: .leading, spacing: 4) {
        Text("ReleasePlane")
          .font(.title2.weight(.semibold))
        Text("Local review, validation, deployment, and production proof")
          .font(.subheadline)
          .foregroundStyle(.secondary)
      }

      Spacer()
      StatusPill(state: model.aggregateState)

      if let lastUpdated = model.lastUpdated {
        Text("Updated \(lastUpdated, style: .relative)")
          .font(.caption)
          .foregroundStyle(.secondary)
      }

      ContentModeToggle(presentation: presentation)

      Button {
        addProject()
      } label: {
        if model.isAddingProject {
          ProgressView()
            .controlSize(.small)
        } else {
          Label("Add Project", systemImage: "folder.badge.plus")
        }
      }
      .disabled(!model.isOnline || model.isAddingProject)

      Button {
        Task { await model.refresh() }
      } label: {
        Label("Refresh", systemImage: "arrow.clockwise")
      }
      .disabled(model.isRefreshing)
    }
    .padding(.horizontal, 24)
    .padding(.vertical, 18)
  }

  @ViewBuilder
  private var projects: some View {
    VStack(alignment: .leading, spacing: 12) {
      sectionTitle("Projects", subtitle: "Choose what to run; policy remains with the daemon.")

      if model.projects.isEmpty {
        emptyCard("No projects registered", icon: "folder.badge.plus")
      } else {
        ForEach(model.projects) { project in
          ProjectCard(
            project: project,
            model: model,
            presentation: presentation
          )
        }
      }
    }
  }

  @ViewBuilder
  private var pendingApprovals: some View {
    VStack(alignment: .leading, spacing: 12) {
      sectionTitle(
        "Approval needed",
        subtitle: "A release is waiting for a human decision before it can continue."
      )

      ForEach(model.pendingApprovals) { approval in
        let run = model.runs.first(where: { $0.id == approval.runId })
        ApprovalCard(
          approval: approval,
          projectName: run.map {
            presentation.projectName(for: $0.projectId, projects: model.projects)
          } ?? "Release approval",
          intent: run?.intent,
          environment: (approval.environment ?? run?.environment).map {
            presentation.environmentName(
              $0,
              projects: model.projects,
              runs: model.runs
            )
          },
          run: run,
          presentation: presentation,
          model: model
        )
      }
    }
  }

  @ViewBuilder
  private var recentRuns: some View {
    VStack(alignment: .leading, spacing: 12) {
      sectionTitle("Recent runs", subtitle: "Live state from the local release control plane.")

      if model.runs.isEmpty {
        emptyCard("No runs yet", icon: "clock.arrow.circlepath")
      } else {
        ForEach(model.runs.prefix(20), id: \.id) { (run: ReleaseRun) in
          let evidence = ReleaseEvidenceSummary(run: run)
          RunCard(
            run: run,
            projectName: presentation.projectName(
              for: run.projectId,
              projects: model.projects
            ),
            branchName: presentation.branchName(
              run.branch,
              projects: model.projects,
              runs: model.runs
            ),
            environmentName: presentation.environmentName(
              run.environment,
              projects: model.projects,
              runs: model.runs
            ),
            evidence: evidence,
            evidenceEnvironmentName: evidence.map {
              presentation.environmentName(
                $0.environment,
                projects: model.projects,
                runs: model.runs
              )
            },
            presentation: presentation
          )
        }
      }
    }
  }

  private func sectionTitle(_ title: String, subtitle: String) -> some View {
    VStack(alignment: .leading, spacing: 2) {
      Text(title)
        .font(.title3.weight(.semibold))
      Text(subtitle)
        .font(.subheadline)
        .foregroundStyle(.secondary)
    }
  }

  private func emptyCard(_ message: String, icon: String) -> some View {
    Label(message, systemImage: icon)
      .foregroundStyle(.secondary)
      .frame(maxWidth: .infinity, alignment: .leading)
      .padding(18)
      .background(.quaternary.opacity(0.4), in: RoundedRectangle(cornerRadius: 12))
  }

  private func actionErrorCallout(_ error: String) -> some View {
    HStack(alignment: .top, spacing: 9) {
      Image(systemName: "exclamationmark.triangle.fill")
        .foregroundStyle(.red)
      VStack(alignment: .leading, spacing: 2) {
        Text("Action did not complete")
          .font(.subheadline.weight(.semibold))
        Text(presentation.diagnosticText(error) ?? "ReleasePlane could not complete the request.")
          .font(.caption)
          .foregroundStyle(.secondary)
          .textSelection(.enabled)
      }
      Spacer(minLength: 0)
    }
    .padding(10)
    .background(.red.opacity(0.07), in: RoundedRectangle(cornerRadius: 8))
  }

  private func addProject() {
    guard let selection = ProjectPicker.chooseRegistration() else { return }
    Task {
      await model.registerProject(
        path: selection.repositoryPath,
        profilePath: selection.profilePath
      )
    }
  }
}

private struct ProjectCard: View {
  let project: Project
  let model: ReleasePlaneModel
  let presentation: PresentationSettings

  var body: some View {
    HStack(spacing: 16) {
      Image(
        systemName: project.approved
          ? "shippingbox.fill" : "lock.trianglebadge.exclamationmark.fill"
      )
      .font(.title2)
      .foregroundStyle(project.approved ? Color.accentColor : .orange)
      .frame(width: 34)

      VStack(alignment: .leading, spacing: 5) {
        HStack(spacing: 8) {
          Text(presentation.projectName(for: project, projects: model.projects))
            .font(.headline)
          Text(project.forge.uppercased())
            .font(.caption2.weight(.semibold))
            .foregroundStyle(.secondary)
            .padding(.horizontal, 6)
            .padding(.vertical, 3)
            .background(.quaternary, in: Capsule())
          Text(project.manifestSource == "local-profile" ? "LOCAL PROFILE" : "REPOSITORY")
            .font(.caption2.weight(.semibold))
            .foregroundStyle(project.manifestSource == "local-profile" ? Color.accentColor : .secondary)
            .padding(.horizontal, 6)
            .padding(.vertical, 3)
            .background(.quaternary, in: Capsule())
          if !project.approved {
            Text("APPROVAL REQUIRED")
              .font(.caption2.weight(.bold))
              .foregroundStyle(.orange)
          }
        }

        Text(presentation.projectPath(for: project, projects: model.projects))
          .font(.caption.monospaced())
          .foregroundStyle(.secondary)
          .lineLimit(1)
          .truncationMode(.middle)

        Text(
          "Default branch: \(presentation.branchName(project.defaultBranch, projects: model.projects, runs: model.runs)) · \(presentation.manifestLabel(project.manifestDigest))"
        )
        .font(.caption)
        .foregroundStyle(.tertiary)
      }

      Spacer(minLength: 12)
      RunActionButtons(project: project, model: model, presentation: presentation)
    }
    .padding(16)
    .background(.background.secondary, in: RoundedRectangle(cornerRadius: 12))
    .overlay {
      RoundedRectangle(cornerRadius: 12)
        .stroke(.separator.opacity(0.45), lineWidth: 1)
    }
  }
}

private struct ApprovalCard: View {
  let approval: Approval
  let projectName: String
  let intent: RunIntent?
  let environment: String?
  let run: ReleaseRun?
  let presentation: PresentationSettings
  let model: ReleasePlaneModel

  var body: some View {
    HStack(spacing: 14) {
      Image(systemName: approval.status.symbolName)
        .font(.title2)
        .foregroundStyle(approval.status.tint)
        .frame(width: 34)

      VStack(alignment: .leading, spacing: 4) {
        Text(title)
          .font(.headline)
        HStack(spacing: 6) {
          if let stepID = presentation.approvalStepName(approval.stepId) {
            Text(stepID)
          }
          if let environment, !environment.isEmpty {
            Text(environment)
          }
          Text("Requested \(approval.requestedAt, style: .relative)")
        }
        .font(.caption)
        .foregroundStyle(.secondary)

        if let run {
          HStack(spacing: 14) {
            ApprovalEvidenceValue(
              label: "Base",
              value: presentation.evidenceValue(run.baseSha?.shortDigest)
            )
            ApprovalEvidenceValue(
              label: "Reviewed head",
              value: presentation.evidenceValue(run.headSha?.shortDigest)
            )
            ApprovalEvidenceValue(
              label: "Tested tree",
              value: presentation.evidenceValue(run.testedTreeSha?.shortDigest)
            )
            ApprovalEvidenceValue(
              label: "Evidence",
              value: "\(run.completedStepCount) steps complete"
            )
          }
          .padding(.top, 4)
        }

        if let pullRequestURL = approval.payloadString("pullRequestUrl") {
          if presentation.contentModeEnabled {
            Label("Pull request prepared", systemImage: "arrow.triangle.pull")
              .font(.caption)
              .foregroundStyle(.secondary)
          } else if let destination = URL(string: pullRequestURL) {
            Link(destination: destination) {
              Label("Open pull request", systemImage: "arrow.up.right.square")
            }
            .font(.caption)
          }
        }
      }

      Spacer(minLength: 12)
      ApprovalActionButtons(approval: approval, model: model)
    }
    .padding(16)
    .background(.orange.opacity(0.07), in: RoundedRectangle(cornerRadius: 12))
    .overlay {
      RoundedRectangle(cornerRadius: 12)
        .stroke(.orange.opacity(0.3), lineWidth: 1)
    }
  }

  private var title: String {
    intent.map { "\(projectName) · \($0.displayName) approval" } ?? projectName
  }
}

private struct ApprovalEvidenceValue: View {
  let label: String
  let value: String

  var body: some View {
    VStack(alignment: .leading, spacing: 1) {
      Text(label.uppercased())
        .font(.system(size: 8, weight: .semibold))
        .foregroundStyle(.tertiary)
      Text(value)
        .font(.caption2.monospaced())
        .foregroundStyle(.secondary)
        .lineLimit(1)
    }
  }
}

private struct RunCard: View {
  let run: ReleaseRun
  let projectName: String
  let branchName: String
  let environmentName: String
  let evidence: ReleaseEvidenceSummary?
  let evidenceEnvironmentName: String?
  let presentation: PresentationSettings

  var body: some View {
    VStack(alignment: .leading, spacing: 12) {
      HStack(spacing: 10) {
        Image(systemName: run.status.symbolName)
          .foregroundStyle(run.status.tint)
          .font(.title3)

        VStack(alignment: .leading, spacing: 2) {
          Text("\(projectName) · \(run.intent.displayName)")
            .font(.headline)
          Text("\(branchName) → \(environmentName)")
            .font(.caption)
            .foregroundStyle(.secondary)
        }

        Spacer()

        Text(run.status.displayName)
          .font(.caption.weight(.semibold))
          .foregroundStyle(run.status.tint)

        Text(run.createdAt, style: .relative)
          .font(.caption)
          .foregroundStyle(.tertiary)
      }

      if !run.steps.isEmpty {
        ProgressView(
          value: Double(run.completedStepCount),
          total: Double(run.steps.count)
        )
        .tint(run.status.tint)

        HStack(spacing: 12) {
          ForEach(Array(run.steps.enumerated()), id: \.element.id) { index, step in
            Label(presentation.stepName(step.name, index: index), systemImage: step.status.symbolName)
              .font(.caption)
              .foregroundStyle(step.status.tint)
              .lineLimit(1)
          }
        }
      }


      ForEach(Array(reviewReports.enumerated()), id: \.offset) { _, report in
        ReviewReportView(report: report, contentModeEnabled: presentation.contentModeEnabled)
      }

      if let repairBranch = run.repairBranch, !repairBranch.isEmpty {
        Label(
          "Agent repairs preserved on \(presentation.branchName(repairBranch, projects: [], runs: [run]))",
          systemImage: "arrow.triangle.branch"
        )
        .font(.caption)
        .foregroundStyle(.secondary)
        .textSelection(.enabled)
      }

      if !failedSteps.isEmpty {
        VStack(alignment: .leading, spacing: 6) {
          ForEach(Array(failedSteps.enumerated()), id: \.element.id) { index, step in
            StepDiagnosticRow(step: step, displayName: presentation.stepName(step.name, index: index), presentation: presentation)
          }
        }
      }

      if let error = run.error, !error.isEmpty {
        Text(presentation.diagnosticText(error) ?? "Run needs attention.")
          .font(.caption)
          .foregroundStyle(.red)
          .textSelection(.enabled)
      }

      if let evidence {
        ProductionProofView(
          evidence: evidence,
          environmentName: evidenceEnvironmentName ?? environmentName,
          presentation: presentation
        )
      }
    }
    .padding(16)
    .background(.background.secondary, in: RoundedRectangle(cornerRadius: 12))
    .overlay {
      RoundedRectangle(cornerRadius: 12)
        .stroke(.separator.opacity(0.45), lineWidth: 1)
    }
  }

  private var failedSteps: [RunStep] {
    run.steps.filter(\.status.isFailure)
  }

  private var reviewReports: [ReviewReport] {
    run.steps.flatMap(\.reviewHistory)
  }
}

private struct StepDiagnosticRow: View {
  let step: RunStep
  let displayName: String
  let presentation: PresentationSettings

  var body: some View {
    HStack(alignment: .top, spacing: 8) {
      Image(systemName: "exclamationmark.triangle.fill")
        .foregroundStyle(.red)
        .font(.caption)
        .padding(.top, 2)

      VStack(alignment: .leading, spacing: 3) {
        HStack(spacing: 6) {
          Text(displayName)
            .font(.caption.weight(.semibold))
          if let exitCode = step.exitCode {
            Text("exit \(exitCode)")
              .font(.caption2.monospaced())
              .foregroundStyle(.secondary)
          }
        }

        if let error = presentation.diagnosticText(step.error) {
          Text(error)
            .font(.caption)
            .foregroundStyle(.red)
            .lineLimit(2)
            .textSelection(.enabled)
        }

        if let output = presentation.diagnosticText(step.output), output != presentation.diagnosticText(step.error) {
          Text(output)
            .font(.caption2.monospaced())
            .foregroundStyle(.secondary)
            .lineLimit(3)
            .textSelection(.enabled)
        }

        if presentation.diagnosticText(step.error) == nil, presentation.diagnosticText(step.output) == nil {
          Text("Step ended without diagnostic output.")
            .font(.caption)
            .foregroundStyle(.secondary)
        }
      }

      Spacer(minLength: 0)
    }
    .padding(8)
    .background(.red.opacity(0.06), in: RoundedRectangle(cornerRadius: 7))
  }

}

private struct ReviewReportView: View {
  let report: ReviewReport
  let contentModeEnabled: Bool

  var body: some View {
    VStack(alignment: .leading, spacing: 7) {
      HStack {
        Label("Codex review", systemImage: "text.magnifyingglass")
          .font(.caption.weight(.semibold))
        Spacer()
        Text("\(report.findings.count) finding\(report.findings.count == 1 ? "" : "s") · \(report.blockingCount) blocking")
          .font(.caption2.monospacedDigit())
          .foregroundStyle(report.blockingCount > 0 ? .red : .secondary)
      }

      Text(contentModeEnabled ? "Review details hidden while Content Mode is on." : report.summary)
        .font(.caption)
        .foregroundStyle(.secondary)

      if !contentModeEnabled {
        ForEach(report.findings) { finding in
          VStack(alignment: .leading, spacing: 2) {
            HStack(spacing: 6) {
              Text(finding.severity.rawValue.uppercased())
                .font(.system(size: 9, weight: .bold))
                .foregroundStyle(finding.blocking ? .red : .orange)
              Text(finding.title)
                .font(.caption.weight(.semibold))
              if let file = finding.file, !file.isEmpty {
                Text(finding.line.map { "\(file):\($0)" } ?? file)
                  .font(.caption2.monospaced())
                  .foregroundStyle(.tertiary)
              }
            }
            Text(finding.body)
              .font(.caption)
              .foregroundStyle(.secondary)
              .textSelection(.enabled)
          }
        }
      }
    }
    .padding(10)
    .background(.blue.opacity(0.05), in: RoundedRectangle(cornerRadius: 8))
  }
}

private struct ProductionProofView: View {
  let evidence: ReleaseEvidenceSummary
  let environmentName: String
  let presentation: PresentationSettings

  var body: some View {
    VStack(alignment: .leading, spacing: 8) {
      HStack {
        Label("Provenance & production proof", systemImage: "checkmark.seal")
          .font(.caption.weight(.semibold))
          .foregroundStyle(.secondary)

        Spacer()

        Label(evidence.verificationLabel, systemImage: verificationSymbol)
          .font(.caption2.weight(.semibold))
          .foregroundStyle(verificationTint)
      }

      HStack(alignment: .top, spacing: 18) {
        EvidenceValue(label: "Tested tree", value: presentation.evidenceValue(evidence.testedTree))
        EvidenceValue(label: "Artifact", value: presentation.evidenceValue(evidence.artifact))
        EvidenceValue(label: "Deployed SHA", value: presentation.evidenceValue(evidence.deployedSha))
        EvidenceValue(label: "Environment", value: environmentName)
      }
    }
    .padding(10)
    .background(.quaternary.opacity(0.35), in: RoundedRectangle(cornerRadius: 8))
  }

  private var verificationSymbol: String {
    if evidence.verified == true { return "checkmark.circle.fill" }
    if evidence.deploymentStatus == .failed { return "xmark.circle.fill" }
    if evidence.deploymentStatus == .interrupted { return "exclamationmark.octagon.fill" }
    if evidence.deploymentStatus == .started { return "clock.fill" }
    return "minus.circle.fill"
  }

  private var verificationTint: Color {
    if evidence.verified == true { return .green }
    if evidence.deploymentStatus == .failed { return .red }
    if evidence.deploymentStatus == .interrupted { return .orange }
    if evidence.deploymentStatus == .started { return .orange }
    return .secondary
  }
}

private struct EvidenceValue: View {
  let label: String
  let value: String

  var body: some View {
    VStack(alignment: .leading, spacing: 2) {
      Text(label.uppercased())
        .font(.system(size: 9, weight: .semibold))
        .foregroundStyle(.tertiary)
      Text(value)
        .font(.caption.monospaced())
        .foregroundStyle(.secondary)
        .lineLimit(1)
        .textSelection(.enabled)
    }
    .frame(maxWidth: .infinity, alignment: .leading)
  }
}
