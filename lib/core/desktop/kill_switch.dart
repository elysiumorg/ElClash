import 'dart:convert';
import 'dart:io';

import 'package:fl_clash/common/path.dart';
import 'package:fl_clash/common/system.dart';
import 'package:fl_clash/core/desktop/helper_client.dart';
import 'package:fl_clash/enum/enum.dart';

const killSwitchPresets = ['codex', 'claude', 'gemini', 'custom'];

final class KillSwitchSettings {
  const KillSwitchSettings({
    this.enabled = false,
    this.presets = const {},
    this.domains = const [],
  });

  factory KillSwitchSettings.fromJson(Map<String, Object?> json) {
    return KillSwitchSettings(
      enabled: json['enabled'] as bool,
      presets: {
        for (final preset in killSwitchPresets)
          if (json[preset] as bool) preset,
      },
      domains: (json['domains'] as List<Object?>).cast<String>(),
    );
  }

  final bool enabled;
  final Set<String> presets;
  final List<String> domains;

  Map<String, Object?> toJson() => {
    'enabled': enabled,
    for (final preset in killSwitchPresets) preset: presets.contains(preset),
    'domains': domains,
  };
}

Future<KillSwitchSettings> readKillSwitch() async {
  if (system.isMacOS) {
    return _macResult(
      await Process.run(appPath.helperPath, ['kill-switch-status']),
    );
  }
  final state = await helperClient.readiness(
    timeout: const Duration(seconds: 2),
  );
  if (state == HelperReadiness.notReady) return const KillSwitchSettings();
  if (state != HelperReadiness.ready) throw StateError(state.name);
  return KillSwitchSettings.fromJson(await helperClient.getKillSwitch());
}

Future<void> saveKillSwitch(
  KillSwitchSettings settings, {
  String? listsUrl,
}) async {
  final payload = settings.toJson();
  final presets = settings.presets.difference({'custom'});
  if (settings.enabled && presets.isNotEmpty) {
    final overrides = await _fetchKillSwitchLists(listsUrl, presets);
    if (overrides.isNotEmpty) {
      payload['presetDomains'] = overrides;
      if (utf8.encode(jsonEncode(payload)).length > 20 * 1024) {
        payload.remove('presetDomains');
      }
    }
  }
  if (system.isMacOS) {
    _macResult(
      await Process.run('/usr/bin/osascript', [
        '-e',
        'on run argv',
        '-e',
        'set cmd to quoted form of (item 1 of argv) & " kill-switch-set " & quoted form of (item 2 of argv)',
        '-e',
        'do shell script cmd with administrator privileges',
        '-e',
        'end run',
        appPath.helperPath,
        jsonEncode(payload),
      ]),
    );
    return;
  }
  if (await system.authorizeCore() == AuthorizeCode.error) {
    throw StateError('The privileged Helper is unavailable');
  }
  await helperClient.setKillSwitch(payload);
}

KillSwitchSettings _macResult(ProcessResult result) {
  if (result.exitCode != 0) {
    throw StateError(result.stderr.toString().trim());
  }
  return KillSwitchSettings.fromJson(
    jsonDecode(result.stdout as String) as Map<String, Object?>,
  );
}

Future<Map<String, List<String>>> _fetchKillSwitchLists(
  String? url,
  Set<String> presets,
) async {
  final uri = Uri.tryParse(url ?? '');
  if (uri == null ||
      !{'https', 'http'}.contains(uri.scheme) ||
      uri.host.isEmpty ||
      uri.userInfo.isNotEmpty) {
    return const {};
  }
  final client = HttpClient();
  try {
    return await _downloadKillSwitchLists(
      client,
      uri,
      presets,
    ).timeout(const Duration(seconds: 5));
  } catch (_) {
    return const {};
  } finally {
    client.close(force: true);
  }
}

Future<Map<String, List<String>>> _downloadKillSwitchLists(
  HttpClient client,
  Uri uri,
  Set<String> presets,
) async {
  final request = await client.getUrl(uri);
  request.headers.set(HttpHeaders.acceptHeader, 'application/json');
  final response = await request.close();
  if (response.statusCode != HttpStatus.ok) return const {};
  final bytes = <int>[];
  await for (final chunk in response) {
    if (bytes.length + chunk.length > 64 * 1024) return const {};
    bytes.addAll(chunk);
  }
  return parseKillSwitchLists(utf8.decode(bytes), presets);
}

Map<String, List<String>> parseKillSwitchLists(
  String source,
  Set<String> presets,
) {
  final decoded = jsonDecode(source);
  if (decoded is! List) return const {};
  final lists = <String, List<String>>{};
  final seen = <String>{};
  for (final entry in decoded) {
    if (entry is! Map ||
        entry['name'] is! String ||
        !presets.contains(entry['name'])) {
      continue;
    }
    final name = entry['name'] as String;
    if (!seen.add(name)) {
      lists.remove(name);
      continue;
    }
    final raw = entry['domains'];
    if (raw is! List || raw.isEmpty || raw.length > 64) continue;
    final domains = raw.map(
      (item) => item is String ? _normalizePresetDomain(item) : null,
    );
    final valid = domains.whereType<String>().toSet();
    if (!domains.contains(null)) lists[name] = valid.toList();
  }
  return lists;
}

final _domainLabel = RegExp(r'^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$');

String? _normalizePresetDomain(String input) {
  final domain = input.trim().toLowerCase().replaceFirst(RegExp(r'\.+$'), '');
  if (domain.length > 253 ||
      !domain.contains('.') ||
      InternetAddress.tryParse(domain) != null ||
      !domain.split('.').every(_domainLabel.hasMatch)) {
    return null;
  }
  return domain;
}
