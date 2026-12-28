import SwiftUI

@main
struct GuoAppTVApp: App {
    @StateObject private var appState = AppState()
    @StateObject private var store: Store
    @StateObject private var hongguoSync: HongguoSync

    init() {
        let store = Store()
        _store = StateObject(wrappedValue: store)
        _hongguoSync = StateObject(wrappedValue: HongguoSync(store: store))
    }

    var body: some Scene {
        WindowGroup {
            ContentView()
                .environmentObject(appState)
                .environmentObject(store)
                .environmentObject(hongguoSync)
        }
    }
}
