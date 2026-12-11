import 'dart:io';

import 'package:fl_clash/common/common.dart';
import 'package:fl_clash/enum/enum.dart';
import 'package:flutter/foundation.dart';
import 'package:path/path.dart';

/// Windows derives the data directory from the executable's product name.
/// On first launch, copy data from the most recent previous name and keep
/// the original directory as a backup.
Future<void> migrateWindowsLegacyData() async {
  if (!Platform.isWindows) return;
  await migrateWindowsData(home: await appPath.homeDirPath);
}

@visibleForTesting
Future<void> migrateWindowsData({required String home}) async {
  final previousHome = join(dirname(home), 'ElyClash');
  await _migrate(
    home: home,
    legacyHome: await _hasData(previousHome)
        ? previousHome
        : join(dirname(home), 'clashx'),
  );
}

Future<bool> _hasData(String home) async =>
    await File(join(home, 'shared_preferences.json')).exists() ||
    await File(join(home, 'database.sqlite')).exists();

@visibleForTesting
Future<void> migrateLegacyData({
  required String home,
  required String legacyHome,
}) => _migrate(home: home, legacyHome: legacyHome);

Future<void> _migrate({
  required String home,
  required String legacyHome,
}) async {
  if (equals(legacyHome, home)) return;
  final legacy = Directory(legacyHome);
  if (!await legacy.exists()) return;
  if (await _hasData(home)) return;
  try {
    await _copyAll(legacy, Directory(home));
    commonPrint.log('Migrated data from $legacyHome to $home');
  } catch (error) {
    commonPrint.log(
      'Failed to migrate data from $legacyHome: $error',
      logLevel: LogLevel.error,
    );
  }
}

Future<void> _copyAll(Directory source, Directory target) async {
  await for (final entity in source.list(followLinks: false)) {
    final name = basename(entity.path);
    // The lock of a previous instance must not be copied; everything else
    // (profiles, database, preferences, core files) must.
    if (name == 'FlClash.lock') continue;
    if (entity is Directory) {
      await _copyAll(entity, Directory(join(target.path, name)));
    } else if (entity is File) {
      await target.create(recursive: true);
      await entity.copy(join(target.path, name));
    }
  }
}
