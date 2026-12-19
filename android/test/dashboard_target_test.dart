import 'dart:async';

import 'package:airclip/main.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/pages/media_picker_page.dart';
import 'package:airclip/services/native_bridge.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const a = {'device_id': 'a', 'name': '电脑 A'};
  const b = {'device_id': 'b', 'name': '电脑 B'};
  const phone = {
    'device_id': 'phone-2',
    'name': '手机 B',
    'platform': 'android',
    'clipboard_pull_supported': true,
  };
  const mac = {'device_id': 'mac', 'name': 'Mac', 'platform': 'macos'};
  const oldMac = {...mac, 'clipboard_pull_supported': false};
  const native = MethodChannel('com.airclip/native');
  const events = MethodChannel('com.airclip/events');
  late List<MethodCall> calls;

  Future<void> openHome(
    WidgetTester tester, {
    List<Map<String, Object>> devices = const [a, b],
    String defaultId = '',
    bool needsSelection = false,
    Map<String, Object> Function(MethodCall)? pullResult,
    Completer<Map<String, String>>? clipboard,
  }) async {
    calls = [];
    final config = {
      'device_id': 'phone',
      'token': 'test-only',
      'default_target_id': defaultId,
      'needs_target_selection': needsSelection,
      'ask_when_multiple': false,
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
        case 'pullClipboardFromPc':
          return pullResult?.call(call);
        case 'getBootstrapState':
          return {'config': config, 'devices': devices};
        case 'probeAndRefreshDevices':
          return {'devices': devices};
        case 'getCachedDevices':
          return devices;
        case 'saveConfig':
          config['default_target_id'] = call.arguments['default_target_id'];
          config['needs_target_selection'] = false;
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

  Finder row(String id) => find.byKey(ValueKey('target:$id'));

  Future<void> tap(WidgetTester tester, String label) async {
    await tester.tap(find.text(label));
    await tester.pumpAndSettle();
  }

  String? targetOf(String method) => calls
      .singleWhere((call) => call.method == method)
      .arguments['target_device_id'];

  for (final action in {
    '任意文件': 'pickFilesAndSend',
    '拉取剪贴板': 'pullClipboardFromPc',
    '发手机剪贴板': 'pushClipboardToPc',
  }.entries) {
    testWidgets('${action.key} must ask every time, even with one online and a pin', (tester) async {
      await openHome(tester, devices: [{...a, 'online': true}, b], defaultId: 'b');
      await tap(tester, action.key);
      expect(tester.getTopLeft(row('b')).dy, lessThan(tester.getTopLeft(row('a')).dy));
      await tap(tester, '取消');
      expect(calls.any((c) => c.method == action.value), isFalse);
      await tap(tester, action.key);
      await tap(tester, '电脑 A');
      expect(targetOf(action.value), 'a');
      await tap(tester, action.key);
      expect(row('b'), findsOneWidget);
      await tap(tester, '取消');
      expect(calls.any((call) => call.method == 'saveConfig'), isFalse);
    });
  }

  testWidgets('pull requires an explicit nonblank source before dispatch', (tester) async {
    await openHome(tester);
    for (final id in ['', ' ', ' a', 'a ']) {
      await expectLater(
        NativeBridge.pullClipboard(targetDeviceId: id),
        throwsArgumentError,
      );
    }
    expect(calls.where((c) => c.method == 'pullClipboardFromPc'), isEmpty);
  });

  testWidgets('unsupported pinned source stays visible for other actions', (tester) async {
    await openHome(
      tester,
      devices: [oldMac, {...phone, 'online': true}],
      defaultId: 'mac',
      pullResult: (_) => {'ok': true, 'kind': 'file', 'message': '文件已保存到下载'},
    );
    await tap(tester, '拉取剪贴板');
    expect(find.text('选择剪贴板来源'), findsOneWidget);
    expect(find.text('当前版本不支持拉取'), findsOneWidget);
    expect(tester.widget<ListTile>(row('mac')).enabled, isFalse);
    expect(tester.widget<ListTile>(row('mac')).onTap, isNull);
    expect(calls.where((c) => c.method == 'pullClipboardFromPc'), isEmpty);
    await tap(tester, '手机 B');
    expect(targetOf('pullClipboardFromPc'), 'phone-2');
    expect(find.text('文件已保存到下载'), findsOneWidget);
    await tap(tester, '任意文件');
    expect(tester.widget<ListTile>(row('mac')).enabled, isTrue);
    expect(find.text('当前版本不支持拉取'), findsNothing);
    await tap(tester, 'Mac');
    expect(targetOf('pickFilesAndSend'), 'mac');
  });

  testWidgets('a sole unsupported device cannot bypass source checks', (tester) async {
    await openHome(tester, devices: [oldMac]);
    await tap(tester, '拉取剪贴板');
    expect(row('mac'), findsNothing);
    expect(find.text('当前版本不支持拉取'), findsOneWidget);
    await tester.pump(const Duration(milliseconds: 1600));
    await tester.tap(find.byTooltip('临时选择拉取来源'));
    await tester.pumpAndSettle();
    expect(find.text('当前版本不支持拉取'), findsOneWidget);
    expect(find.textContaining('原置顶设备已移除'), findsNothing);
    expect(tester.widget<ListTile>(row('mac')).enabled, isFalse);
    await tap(tester, '取消');
    expect(calls.where((c) => c.method == 'pullClipboardFromPc'), isEmpty);
  });

  testWidgets('unknown support, offline and failed probes do not disable pull', (tester) async {
    await openHome(tester, devices: [
      {...mac, 'online': true},
      {...a, 'lan_probe_failed': true, 'clipboard_pull_supported': 'false'},
      {...phone, 'online': false},
    ]);
    await tap(tester, '拉取剪贴板');
    expect(find.text('拉取能力未知'), findsNWidgets(2));
    expect(find.textContaining('局域网探测失败'), findsOneWidget);
    expect(find.textContaining('Android · 离线'), findsOneWidget);
    expect(find.text('当前版本不支持拉取'), findsNothing);
    for (final id in ['mac', 'a', 'phone-2']) {
      expect(tester.widget<ListTile>(row(id)).enabled, isTrue);
    }
    await tap(tester, 'Mac');
    expect(targetOf('pullClipboardFromPc'), 'mac');
  });

  for (final action in ['cancel', 'dismiss', 'approve', 'support changed', 'error']) {
    testWidgets('online pull stays bound to the selected source on $action', (tester) async {
      final devices = <Map<String, Object>>[a, {
        ...b, 'platform': 'windows', 'online': true, 'epoch': 4, 'revision': 7, 'lan_cert_fp': 'fp-b',
      }];
      await openHome(
        tester,
        devices: devices,
        defaultId: 'a',
        pullResult: (call) {
          if (call.arguments['allow_wan'] != true) {
            return {'ok': false, 'kind': 'wan_choice'};
          }
          if (action == 'error') throw PlatformException(code: 'test');
          return {'ok': true, 'kind': 'text', 'message': '已复制'};
        },
      );
      final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
      await tap(tester, '拉取剪贴板');
      await tester.tap(row('b'));
      // The dashboard progress indicator animates while the dialog is open.
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));
      await tester.pump(const Duration(milliseconds: 300));
      expect(find.textContaining('「电脑 B」'), findsOneWidget);
      expect(find.textContaining('ID：b'), findsOneWidget);
      final pulls = calls.where((c) => c.method == 'pullClipboardFromPc');
      const binding = {'target_device_id': 'b', 'epoch': 4, 'revision': 7, 'lan_cert_fp': 'fp-b'};
      expect(pulls.single.arguments, binding);
      if (action == 'support changed') {
        devices[1] = {...devices[1], 'clipboard_pull_supported': false};
        home.onProbe();
        await tester.pump();
        await tester.pump();
      }
      if (action == 'dismiss') {
        await tester.tapAt(const Offset(10, 10));
        await tester.pumpAndSettle();
      } else {
        await tap(tester, action == 'cancel' ? '取消' : '通过公网获取');
      }
      final cancellations = calls.where((c) => c.method == 'cancelClipboardPull');
      expect(cancellations.length, action == 'approve' ? 0 : 1);
      if (cancellations.isNotEmpty) expect(cancellations.single.arguments, isNull);
      final submitted = action == 'approve' || action == 'error';
      expect(pulls.length, submitted ? 2 : 1);
      if (submitted) {
        expect(pulls.last.arguments, {
          ...binding,
          'allow_wan': true,
        });
      }
      expect(calls.where((c) => c.method == 'saveConfig'), isEmpty);
    });
  }

  for (final system in [false, true]) {
    final method = system ? 'pickMediaAndSend' : 'sendMediaUris';
    testWidgets('$method keeps the displayed peer across media selection', (
      tester,
    ) async {
      final devices = <Map<String, Object>>[a, b];
      await openHome(tester, devices: devices);
      final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
      await tester.tap(find.text('图片 / 视频'));
      await tester.pumpAndSettle();
      await tap(tester, '电脑 A');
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
      expect(calls.any((c) => c.method == 'saveConfig'), isFalse);
    });
  }

  testWidgets('a new LAN peer during clipboard read only affects later taps', (
    tester,
  ) async {
    final clipboard = Completer<Map<String, String>>();
    final devices = <Map<String, Object>>[{...a, 'online': true}, b];
    await openHome(tester, devices: devices, clipboard: clipboard);
    await tap(tester, '发手机剪贴板');
    await tester.tap(row('a'));
    await tester.pump();
    devices[1] = {...b, 'lan_reachable': true};
    tester.widget<DashboardPage>(find.byType(DashboardPage)).onProbe();
    await tester.pump();
    await tester.pump();
    clipboard.complete({'text': 'synthetic'});
    await tester.pumpAndSettle();
    expect(targetOf('pushClipboardToPc'), 'a');
    await tester.tap(find.text('任意文件'));
    await tester.pumpAndSettle();
    await tap(tester, '电脑 B');
    expect(targetOf('pickFilesAndSend'), 'b');
  });

  testWidgets('removed pin requires one explicit confirmation', (
    tester,
  ) async {
    await openHome(tester, devices: [{...b, 'online': true}], needsSelection: true);
    expect(find.text('待确认'), findsOneWidget);
    for (final label in ['任意文件', '图片 / 视频', '发手机剪贴板']) {
      await tap(tester, label);
      expect(row('b'), findsOneWidget);
      await tap(tester, '取消');
    }
    expect(find.byType(MediaPickerPage), findsNothing);
    expect(calls.where((call) => const {
      'saveConfig', 'pickFilesAndSend', 'pullClipboardFromPc', 'pushClipboardToPc',
    }.contains(call.method)), isEmpty);
    await tap(tester, '拉取剪贴板');
    expect(targetOf('pullClipboardFromPc'), 'b');
    expect(find.text('待确认'), findsOneWidget);
    await tap(tester, '任意文件');
    await tester.tap(row('b'));
    await tester.pumpAndSettle();
    expect(targetOf('pickFilesAndSend'), 'b');
    expect(find.text('待确认'), findsNothing);
    expect(calls.any((c) => c.method == 'saveConfig'), isFalse);
  });

  testWidgets('same-name rows stay fixed across refresh and removal aborts', (tester) async {
    final devices = <Map<String, Object>>[a, {...b, 'name': '电脑 A'}];
    await openHome(tester, devices: devices);
    final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
    await tap(tester, '任意文件');
    expect(find.text('电脑 A'), findsNWidgets(2));
    final pos = tester.getCenter(row('a'));
    devices.removeAt(0);
    home.onProbe();
    await tester.pumpAndSettle();
    expect(tester.getCenter(row('a')), pos);
    await tester.tapAt(pos);
    await tester.pumpAndSettle();
    expect(calls.any((c) => c.method == 'pickFilesAndSend'), isFalse);
  });

  testWidgets('sole peer is direct after self and duplicate filtering', (tester) async {
    await openHome(tester, devices: [b, b, {'device_id': 'phone'}]);
    await tap(tester, '拉取剪贴板');
    expect(targetOf('pullClipboardFromPc'), 'b');
  });

  testWidgets('only settings can pin and unpin a device', (tester) async {
    await openHome(tester);
    await tap(tester, '设置');
    await tap(tester, '置顶设备');
    await tap(tester, '电脑 B');
    await tap(tester, '置顶设备');
    await tap(tester, '取消置顶');
    expect(calls.where((c) => c.method == 'saveConfig').map((c) => c.arguments), [
      {'default_target_id': 'b'},
      {'default_target_id': ''},
    ]);
  });

  testWidgets('missing pin cannot silently redirect to another peer', (tester) async {
    await openHome(tester, devices: [b], defaultId: 'a');
    await tap(tester, '任意文件');
    expect(row('a'), findsNothing);
    await tester.tap(row('b'));
    await tester.pumpAndSettle();
    expect(targetOf('pickFilesAndSend'), 'b');
  });
}
