import 'dart:io';

import 'package:fl_clash/common/data_migration.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:path/path.dart';

void main() {
  late Directory root;
  late String home;
  late String legacy;

  setUp(() {
    root = Directory.systemTemp.createTempSync('data_migration');
    home = join(root.path, 'ElClash');
    legacy = join(root.path, 'clashx');
  });

  tearDown(() {
    if (root.existsSync()) root.deleteSync(recursive: true);
  });

  void seedLegacy() {
    File(join(legacy, 'shared_preferences.json'))
      ..createSync(recursive: true)
      ..writeAsStringSync('{"legacy":true}');
    File(join(legacy, 'database.sqlite'))
      ..createSync(recursive: true)
      ..writeAsStringSync('db');
    File(join(legacy, 'FlClash.lock')).writeAsStringSync('pid');
    File(join(legacy, 'profiles', '1.yaml'))
      ..createSync(recursive: true)
      ..writeAsStringSync('profile');
    Directory(join(legacy, 'logs')).createSync(recursive: true);
    File(join(legacy, 'logs', 'app.log')).writeAsStringSync('log');
  }

  test('copies the old directory into a fresh one', () async {
    seedLegacy();

    await migrateLegacyData(home: home, legacyHome: legacy);

    expect(
      File(join(home, 'shared_preferences.json')).readAsStringSync(),
      '{"legacy":true}',
    );
    expect(File(join(home, 'database.sqlite')).existsSync(), isTrue);
    expect(File(join(home, 'profiles', '1.yaml')).existsSync(), isTrue);
    expect(File(join(home, 'logs', 'app.log')).existsSync(), isTrue);
    expect(
      File(join(home, 'FlClash.lock')).existsSync(),
      isFalse,
      reason: 'a stale lock of the previous instance must not come along',
    );
    expect(
      Directory(legacy).existsSync(),
      isTrue,
      reason: 'the old directory stays as a backup',
    );
  });

  test('skips a home that already holds data', () async {
    seedLegacy();
    File(join(home, 'shared_preferences.json'))
      ..createSync(recursive: true)
      ..writeAsStringSync('{"new":true}');

    await migrateLegacyData(home: home, legacyHome: legacy);

    expect(
      File(join(home, 'shared_preferences.json')).readAsStringSync(),
      '{"new":true}',
    );
    expect(File(join(home, 'database.sqlite')).existsSync(), isFalse);
  });

  test('prefers the most recent Windows product directory', () async {
    seedLegacy();
    File(join(root.path, 'ElyClash', 'shared_preferences.json'))
      ..createSync(recursive: true)
      ..writeAsStringSync('{"recent":true}');

    await migrateWindowsData(home: home);

    expect(
      File(join(home, 'shared_preferences.json')).readAsStringSync(),
      '{"recent":true}',
    );
    expect(File(join(home, 'database.sqlite')).existsSync(), isFalse);
  });

  test('finds data from the original Windows product directory', () async {
    seedLegacy();

    await migrateWindowsData(home: home);

    expect(File(join(home, 'database.sqlite')).existsSync(), isTrue);
  });

  test('does nothing when the old directory is missing', () async {
    await migrateLegacyData(home: home, legacyHome: legacy);

    expect(Directory(home).existsSync(), isFalse);
  });

  test('does nothing when both paths are the same', () async {
    seedLegacy();

    await migrateLegacyData(home: legacy, legacyHome: legacy);

    expect(File(join(legacy, 'FlClash.lock')).existsSync(), isTrue);
  });
}
