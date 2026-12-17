import 'dart:async';

import 'package:airclip/main.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/pages/media_picker_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const a = {'device_id': 'a', 'name': '电脑 A'};
  const b = {'device_id': 'b', 'name': '电脑 B'};
  const native = MethodChannel('com.airclip/native');
  const events = MethodChannel('com.airclip/events');
  late List<MethodCall> calls;

  Future<void> openHome(
    WidgetTester tester, {
    List<Map<String, Object>> devices = const [a, b],
    String defaultId = '',
    Completer<Map<String, String>>? clipboard,
  }) async {
    calls = [];
    final config = {
      'device_id': 'phone',
      'token': 'test-only',
      'default_target_id': defaultId,
    };
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(events, (_) async => null);
    messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
      if (call.method == 'Clipboard.getData') {
        return clipboard?.future ?? {'text': 'synthetic'};
      }
      return null;
    });
    messenger.setMockMethodCallHandler(native, (call) async {
      calls.add(call);
      switch (call.method) {
        case 'getBootstrapState':
          return {'config': config, 'devices': devices};
        case 'probeAndRefreshDevices':
          return {'devices': devices};
        case 'getCachedDevices':
          return devices;
        case 'saveConfig':
          config['default_target_id'] = call.arguments['default_target_id'];
          return config;
        case 'getConfig':
          return config;
        default:
          return null;
      }
    });
    addTearDown(() {
      messenger.setMockMethodCallHandler(native, null);
      messenger.setMockMethodCallHandler(events, null);
      messenger.setMockMethodCallHandler(SystemChannels.platform, null);
      tester.view.resetPhysicalSize();
      tester.view.resetDevicePixelRatio();
    });
    tester.view.physicalSize = const Size(440, 1050);
    tester.view.devicePixelRatio = 1;
    await tester.pumpWidget(const AirClipApp());
    await tester.pumpAndSettle();
  }

  bool selected(WidgetTester tester, String name) => tester
      .widget<ChoiceChip>(find.widgetWithText(ChoiceChip, name))
      .selected;

  String? targetOf(String method) => calls
      .singleWhere((call) => call.method == method)
      .arguments['target_device_id'];

  for (final action in {
    '任意文件': 'pickFilesAndSend',
    '取电脑剪贴板': 'pullClipboardFromPc',
    '发手机剪贴板': 'pushClipboardToPc',
  }.entries) {
    testWidgets('${action.key} pins the highlighted offline peer without a default', (
      tester,
    ) async {
      await openHome(tester);
      expect(selected(tester, '电脑 A'), isTrue);
      await tester.tap(find.text(action.key));
      await tester.pumpAndSettle();
      expect(targetOf(action.value), 'a');
      expect(calls.any((call) => call.method == 'saveConfig'), isFalse);
    });
  }

  for (final system in [false, true]) {
    final method = system ? 'pickMediaAndSend' : 'sendMediaUris';
    testWidgets('$method keeps the displayed peer across media selection', (
      tester,
    ) async {
      final devices = <Map<String, Object>>[a, b];
      await openHome(tester, devices: devices);
      expect(selected(tester, '电脑 A'), isTrue);
      final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
      await tester.tap(find.text('图片 / 视频'));
      await tester.pumpAndSettle();
      devices[1] = {...b, 'lan_reachable': true};
      home.onProbe();
      await tester.pumpAndSettle();
      final picker = find.byType(MediaPickerPage);
      final name = tester.widget<MediaPickerPage>(picker).targetName;
      if (system) {
        await tester.tap(find.byTooltip('使用系统选择器'));
      } else {
        Navigator.of(tester.element(picker)).pop(['content://test/image']);
      }
      await tester.pumpAndSettle();
      expect(targetOf(method), 'a');
      expect(name, '电脑 A');
      expect(selected(tester, '电脑 B'), isTrue);
    });
  }

  testWidgets('a new LAN peer during clipboard read only affects later taps', (
    tester,
  ) async {
    final clipboard = Completer<Map<String, String>>();
    final devices = <Map<String, Object>>[{...a, 'online': true}, b];
    await openHome(tester, devices: devices, clipboard: clipboard);
    expect(selected(tester, '电脑 A'), isTrue);
    await tester.tap(find.text('发手机剪贴板'));
    await tester.pump();
    devices[1] = {...b, 'lan_reachable': true};
    await tester.tap(find.text('探测'));
    await tester.pump();
    await tester.pump();
    expect(selected(tester, '电脑 B'), isTrue);
    clipboard.complete({'text': 'synthetic'});
    await tester.pumpAndSettle();
    expect(targetOf('pushClipboardToPc'), 'a');
    await tester.tap(find.text('任意文件'));
    await tester.pumpAndSettle();
    expect(targetOf('pickFilesAndSend'), 'b');
  });

  testWidgets('explicit chip selection overrides the reachable peer', (
    tester,
  ) async {
    await openHome(tester, devices: [{...a, 'lan_reachable': true}, b]);
    await tester.tap(find.widgetWithText(ChoiceChip, '电脑 B'));
    await tester.pumpAndSettle();
    expect(selected(tester, '电脑 B'), isTrue);
    await tester.tap(find.text('任意文件'));
    await tester.pumpAndSettle();
    expect(targetOf('pickFilesAndSend'), 'b');
  });

  testWidgets('missing default stays pinned and the only other peer is selectable', (
    tester,
  ) async {
    await openHome(tester, devices: [b], defaultId: 'a');
    expect(find.text('默认设备（未发现）a'), findsOneWidget);
    await tester.tap(find.text('任意文件'));
    await tester.pumpAndSettle();
    expect(targetOf('pickFilesAndSend'), 'a');
    expect(selected(tester, '电脑 B'), isFalse);
    await tester.tap(find.widgetWithText(ChoiceChip, '电脑 B'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('取电脑剪贴板'));
    await tester.pumpAndSettle();
    expect(targetOf('pullClipboardFromPc'), 'b');
  });
}
