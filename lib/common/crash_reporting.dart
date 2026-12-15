import 'dart:async';
import 'dart:io';

import 'package:firebase_core/firebase_core.dart';
import 'package:firebase_crashlytics/firebase_crashlytics.dart';
import 'package:flutter/foundation.dart';

import 'constant.dart';

final crashReporting = CrashReporting();

class CrashReporting {
  FirebaseCrashlytics? _client;
  final _coreErrorTimes = <String, Duration>{};
  final _clock = Stopwatch()..start();

  bool get enabled => _client != null;

  Future<void> initialize() async {
    if (!kReleaseMode || !(Platform.isAndroid || Platform.isMacOS)) return;
    try {
      await Firebase.initializeApp();
      final client = FirebaseCrashlytics.instance;
      await client.setCrashlyticsCollectionEnabled(true);
      await client.setCustomKey('core_version', coreVersionDefine);
      _client = client;
    } catch (error) {
      // Firebase configuration is optional for local and distributed builds.
      debugPrint('Crashlytics unavailable: ${error.runtimeType}');
    }
  }

  void recordAppError(Object error, StackTrace? stack, {required bool fatal}) {
    // Exception messages can contain subscription URLs or configuration data.
    _record('App exception (${error.runtimeType})', stack, fatal: fatal);
  }

  void recordCoreError(String payload) {
    if (!enabled) return;
    // The full payload can contain addresses, credentials or profile data.
    final category = switch (payload) {
      final text when text.startsWith('Start DNS server') => 'DNS listener',
      final text when text.startsWith('External controller ') => 'Controller',
      final text when text.startsWith('[GEO] ') => 'GEO database',
      final text when text.startsWith('[TUN] ') => 'TUN',
      final text
          when text.startsWith('Start ') && text.contains(' server error:') =>
        'Inbound listener',
      _ => 'Other',
    };
    final now = _clock.elapsed;
    final previous = _coreErrorTimes[category];
    if (previous != null && now - previous < const Duration(minutes: 5)) {
      return;
    }
    _coreErrorTimes[category] = now;
    _record('Core error log ($category)', StackTrace.current, fatal: false);
  }

  void _record(String reason, StackTrace? stack, {required bool fatal}) {
    final client = _client;
    if (client == null) return;
    unawaited(_send(client, reason, stack, fatal: fatal));
  }

  Future<void> _send(
    FirebaseCrashlytics client,
    String reason,
    StackTrace? stack, {
    required bool fatal,
  }) async {
    try {
      await client.recordError(
        reason,
        stack,
        reason: reason,
        printDetails: false,
        fatal: fatal,
      );
    } catch (error) {
      debugPrint('Crashlytics report failed: ${error.runtimeType}');
    }
  }
}
