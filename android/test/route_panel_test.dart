import 'dart:async';

import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/widgets/route_panel.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  final local = AirClipConfig.empty().copyWith(token: 'synthetic');
  final server = local.copyWith(serverUrl: 'https://example.invalid');
  const peer = 'one';
  const url = '10.0.0.2:18443';
  Map snapshot({
    int mask = 2,
    int? conflict,
    bool off = false,
    String binding = 'v1',
    String? error,
  }) => {
    'ok': true,
    'epoch': 1,
    'disconnect': off,
    'serverError': error,
    'rows': {
      peer: {
        'name': 'Desk',
        'binding': binding,
        'mask': mask,
        'conflict': conflict,
        'address': '',
      },
    },
  };

  tearDown(RoutePanel.resetForGroup);

  test('blocked public-only preferences never imply LAN or relay', () {
    for (var bits = 1; bits <= 7; bits++) {
      RoutePanel.state.value = snapshot(mask: bits);
      expect(RoutePanel.mask(local, peer), bits & 1);
      expect(RoutePanel.description(local, peer), isNot(contains('P2P')));
      expect(RoutePanel.description(local, peer), isNot(contains('公网中转')));
      expect(RoutePanel.mask(server, peer), bits);
      RoutePanel.state.value = snapshot(mask: bits, off: true);
      expect(RoutePanel.mask(server, peer), bits & 1);
      expect(RoutePanel.description(server, peer), contains('已完全断开服务器'));
    }
    RoutePanel.resetForGroup(loading: true);
    expect(RoutePanel.mask(server, peer), 0);
    RoutePanel.resetForGroup();
    expect(RoutePanel.mask(local.copyWith(allowLan: false), peer), 0);
  });

  Future<void> open(
    WidgetTester tester,
    AirClipConfig cfg, {
    VoidCallback? configure,
  }) async {
    tester.view.physicalSize = const Size(410, 1060);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: RoutePanel(
            config: cfg,
            expanded: true,
            onConfigureServer: configure,
          ),
        ),
      ),
    );
    await tester.tap(find.text('Desk'));
    await tester.pumpAndSettle();
  }

  testWidgets(
    'invalid saved base remains editable and blocks both public routes',
    (tester) async {
      final bad = AirClipConfig.fromMap({
        'server_url': 'https://',
        'server_url_valid': false,
        'connection_epoch': 5,
        'token': 'synthetic',
      }).copyWith(deviceName: 'Phone');
      expect(bad.serverUrl, 'https://');
      expect(bad.connectionEpoch, 5);
      expect(bad.invalidServerUrl, isTrue);
      expect(
        bad.copyWith(serverUrl: 'http://[::1]:8080/path').hasServerUrl,
        isTrue,
      );
      RoutePanel.state.value = snapshot(mask: 2, conflict: 6);
      expect(RoutePanel.mask(bad, peer), 0);
      expect(RoutePanel.description(bad, peer), contains('服务器地址无效'));
      await open(tester, bad, configure: () {});
      expect(find.text('配置服务器'), findsOneWidget);
      expect(
        tester
            .widgetList<SwitchListTile>(find.byType(SwitchListTile))
            .where((s) => s.onChanged == null && !s.value),
        hasLength(2),
      );
    },
  );

  for (final off in [false, true]) {
    testWidgets(
      'blocked switches and both public conflict choices stay off ($off)',
      (tester) async {
        RoutePanel.state.value = snapshot(off: off, conflict: 3);
        var configured = false;
        await open(
          tester,
          off ? server : local,
          configure: () => configured = true,
        );
        final switches = tester
            .widgetList<SwitchListTile>(
              find.descendant(
                of: find.byType(BottomSheet),
                matching: find.byType(SwitchListTile),
              ),
            )
            .toList();
        expect(switches, hasLength(3));
        expect(switches.every((s) => !s.value), isTrue);
        expect(switches.where((s) => s.onChanged == null), hasLength(2));
        final presets = tester
            .widgetList<ListTile>(find.byType(ListTile))
            .where((t) => t.leading is Icon);
        expect(
          presets.where((t) => !t.enabled && t.onTap == null),
          hasLength(2),
        );
        await tester.tap(find.text(off ? '前往网络与传输' : '配置服务器'));
        await tester.pumpAndSettle();
        expect(configured, isTrue);
      },
    );
  }

  testWidgets(
    'an address edit during refresh never writes a masked preference',
    (tester) async {
      final old = snapshot(conflict: 3);
      RoutePanel.state.value = old;
      final delayed = Completer<Map>();
      final writes = <Map>[];
      final messenger = tester.binding.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(RoutePanel.bridge, (call) async {
        final args = call.arguments as Map?;
        if (args == null && writes.isEmpty) return delayed.future;
        if (args != null) writes.add(args);
        return snapshot(conflict: 3, binding: 'v2');
      });
      addTearDown(
        () => messenger.setMockMethodCallHandler(RoutePanel.bridge, null),
      );
      await open(tester, local);
      final refresh = RoutePanel.sync();
      await tester.enterText(find.byType(TextFormField), url);
      await tester.ensureVisible(find.text('保存'));
      await tester.tap(find.text('保存'));
      await tester.pumpAndSettle();
      expect(writes.single, {'id': peer, 'binding': 'v1', 'address': url});
      delayed.complete(old);
      await tester.pumpAndSettle();
      expect(await refresh, isFalse);
      expect(RoutePanel.row(peer)['binding'], 'v2');
    },
  );

  testWidgets(
    'temporary outage keeps preferences editable and a changed binding closes saving',
    (tester) async {
      RoutePanel.state.value = snapshot(error: '公网策略同步超时');
      await open(tester, server);
      expect(find.textContaining('公网暂不可用'), findsWidgets);
      final direct = tester.widget<SwitchListTile>(
        find.widgetWithText(SwitchListTile, 'P2P 直连'),
      );
      expect(direct.value, isTrue);
      expect(direct.onChanged, isNotNull);
      RoutePanel.state.value = snapshot(binding: 'new-group');
      await tester.pumpAndSettle();
      expect(find.textContaining('重新打开'), findsOneWidget);
      expect(find.text('保存'), findsNothing);
    },
  );
}
