# Firebase Crashlytics

Crashlytics runs in configured Android and macOS release builds. Flutter errors
and uncaught Dart exceptions use the app error type and stack trace. Core
`error` events sent to Flutter are recorded as non-fatal issues with a fixed
category. A category is reported at most once per five minutes per app process.
The full core log message stays on the device. Core events reach Crashlytics
while the Flutter app is running and connected to the core.

Register the production app ID `com.follow.clashx` for each platform in
Firebase. The Android Gradle build uses `com.follow.clashx.dev` for unsigned
local release builds, so add that Android registration to the same project if
you use those builds for testing.

- Android reads `android/app/google-services.json`. Set the
  `FIREBASE_ANDROID_CONFIG` GitHub Actions secret to the JSON contents for CI.
  The Google Services and Crashlytics Gradle plugins run when this file exists.
- macOS bundles `macos/Runner/GoogleService-Info.plist` into release builds. Set
  the `FIREBASE_MACOS_CONFIG` Actions secret to the plist contents for CI.
  For symbolicated native reports, upload the release dSYM using Firebase's
  [Apple symbol upload instructions](https://firebase.google.com/docs/crashlytics/get-deobfuscated-reports).

After configuring Firebase, verify the integration with a test exception in a
release build and check the Crashlytics dashboard after restarting the app.
