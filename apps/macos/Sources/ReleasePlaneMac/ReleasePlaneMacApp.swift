import AppKit
import ReleasePlaneKit
import SwiftUI

final class ReleasePlaneAppDelegate: NSObject, NSApplicationDelegate {
  private let daemonSupervisor = DaemonSupervisor()

  func applicationDidFinishLaunching(_ notification: Notification) {
    NSApplication.shared.setActivationPolicy(.accessory)
    daemonSupervisor.startBundledDaemonIfAvailable()
  }
}

@main
@MainActor
struct ReleasePlaneMacApp: App {
  @NSApplicationDelegateAdaptor(ReleasePlaneAppDelegate.self) private var appDelegate
  @State private var model: ReleasePlaneModel
  @State private var presentation: PresentationSettings

  init() {
    let client = ReleasePlaneClient(configuration: .fromEnvironment())
    _model = State(initialValue: ReleasePlaneModel(service: client))
    _presentation = State(initialValue: PresentationSettings())
  }

  var body: some Scene {
    MenuBarExtra {
      MenuBarView(model: model, presentation: presentation)
    } label: {
      Image(systemName: model.aggregateState.symbolName)
        .accessibilityLabel(model.aggregateState.displayName)
    }
    .menuBarExtraStyle(.window)

    WindowGroup("ReleasePlane", id: "dashboard") {
      DashboardView(model: model, presentation: presentation)
    }
    .defaultSize(width: 920, height: 680)
    .windowResizability(.contentMinSize)
  }
}
