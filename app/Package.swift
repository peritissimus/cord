// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "Cord",
    platforms: [.macOS(.v14)],
    targets: [
        .executableTarget(name: "Cord", path: "Sources/Cord")
    ]
)
