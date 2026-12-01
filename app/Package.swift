// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "MacMessenger",
    platforms: [
        .macOS(.v13)
    ],
    products: [
        .executable(name: "MacMessenger", targets: ["MacMessenger"])
    ],
    targets: [
        .executableTarget(
            name: "MacMessenger",
            path: "Sources/MacMessenger"
        )
    ]
)
