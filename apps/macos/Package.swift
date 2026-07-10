// swift-tools-version: 6.2

import PackageDescription

let package = Package(
  name: "ReleasePlaneMac",
  platforms: [
    .macOS(.v14)
  ],
  products: [
    .executable(name: "ReleasePlaneMac", targets: ["ReleasePlaneMac"])
  ],
  targets: [
    .target(name: "ReleasePlaneKit"),
    .executableTarget(
      name: "ReleasePlaneMac",
      dependencies: ["ReleasePlaneKit"]
    ),
    .testTarget(
      name: "ReleasePlaneKitTests",
      dependencies: ["ReleasePlaneKit"]
    ),
    .testTarget(
      name: "ReleasePlaneMacTests",
      dependencies: ["ReleasePlaneMac"]
    ),
  ]
)
