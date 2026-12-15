import 'package:fl_clash/core/desktop/kill_switch.dart';
import 'package:fl_clash/models/provider_headers.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('reads the lists URL from the subscription headers', () {
    const headers = ProviderHeaders({
      'flclashx-kill-switch-lists': ' https://example.org/lists.json ',
    });
    expect(headers.killSwitchListsUrl, 'https://example.org/lists.json');
  });

  test('accepts domains only for selected presets and normalizes them', () {
    final lists = parseKillSwitchLists(
      '''
      [
        {"name": "gemini", "domains": [" Gemini.Google.com. ", "gemini.google.com"]},
        {"name": "codex", "domains": ["api.openai.com"]},
        {"name": "claude", "domains": []}
      ]
      ''',
      {'gemini', 'claude'},
    );
    expect(lists, {
      'gemini': ['gemini.google.com'],
    });
  });

  test('uses the helper defaults for duplicate or invalid entries', () {
    final lists = parseKillSwitchLists(
      '''
      [
        {"name": "gemini", "domains": ["gemini.google.com"]},
        {"name": "gemini", "domains": ["example.org"]},
        {"name": "codex", "domains": ["api.openai.com", "127.0.0.1"]},
        {"name": "claude", "domains": ["api.anthropic.com"]}
      ]
      ''',
      {'gemini', 'codex', 'claude'},
    );
    expect(lists, {
      'claude': ['api.anthropic.com'],
    });
  });
}
