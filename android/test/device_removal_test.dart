import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/devices_page.dart';
import 'package:airclip/services/native_bridge.dart';
import 'package:airclip/widgets/route_panel.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const channel = MethodChannel('com.airclip/native');
  const fields = {
    'name': 'Same',
    'platform': 'macos',
    'epoch': 7,
    'revision': 3,
    'online': false,
    'lan_reachable': false,
  };
  const old = {...fields, 'device_id': 'old-123456'};
  const other = {...fields, 'device_id': 'new-123456'};
  late List<Map<String, Object>> rows;
  late List<MethodCall> calls;
  late List<String> removed;

  Future<void> open(WidgetTester tester, {bool becomesOnline = false}) async {
    rows = [
      old,
      other,
      {...old, 'device_id': 'lan', 'lan_reachable': true},
      {...old, 'device_id': 'server', 'online': true},
    ];
    calls = [];
    removed = [];
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method == 'managedDevices') return rows;
      calls.add(call);
      if (becomesOnline) {
        rows[0] = {...old, 'online': true};
        return false;
      }
      if (call.method == 'addDevice' || call.method == 'restoreDevice') {
        final index = rows.indexWhere((row) => row['device_id'] == call.arguments['id']);
        rows[index] = {...rows[index], 'visible': true, 'removed': false};
      } else {
        rows.removeWhere((row) => row['device_id'] == call.arguments['id']);
      }
      return true;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    await tester.pumpWidget(MaterialApp(home: DevicesPage(onRemoved: removed.add)));
    await tester.pumpAndSettle();
  }

  Future<void> request(WidgetTester tester) async {
    await tester.tap(find.descendant(
      of: find.byKey(const ValueKey('old-123456')),
      matching: find.byTooltip('移除离线设备'),
    ));
    await tester.pumpAndSettle();
    expect(find.textContaining('设备 ID：old-123456'), findsOneWidget);
  }

  testWidgets('only confirmed offline ID is removed, even for matching names and suffixes', (tester) async {
    await open(tester);
    expect(find.byTooltip('移除离线设备'), findsNWidgets(2));
    await request(tester);
    await tester.tap(find.text('取消'));
    await tester.pumpAndSettle();
    expect(calls, isEmpty);
    await request(tester);
    await tester.tap(find.text('确认移除'));
    await tester.pumpAndSettle();
    expect(calls.single.method, 'removeOfflineDevice');
    expect(calls.single.arguments, {'id': 'old-123456', 'epoch': 7, 'revision': 3});
    expect(removed, ['old-123456']);
    expect(find.byKey(const ValueKey('old-123456')), findsNothing);
    expect(find.byKey(const ValueKey('new-123456')), findsOneWidget);
  });

  testWidgets('confirmation cannot remove a peer that came online', (tester) async {
    await open(tester, becomesOnline: true);
    await request(tester);
    await tester.tap(find.text('确认移除'));
    await tester.pumpAndSettle();
    expect(removed, isEmpty);
    expect(find.textContaining('列表已变化'), findsOneWidget);
    expect(find.byKey(const ValueKey('old-123456')), findsOneWidget);
    expect(find.byTooltip('移除离线设备'), findsOneWidget);
  });

  testWidgets('Dev20 other and removed devices require explicit full-ID actions', (tester) async {
    await open(tester);
    rows = [
      {...old, 'visible': false, 'removed': true, 'online': true, 'lan_cert_fp': 'first'},
      {...other, 'visible': false, 'lan_cert_fp': 'second'},
    ];
    await tester.tap(find.byTooltip('刷新列表'));
    await tester.pumpAndSettle();
    expect(find.text('其他设备'), findsOneWidget);
    expect(find.byTooltip('编辑设备'), findsNothing);
    expect(find.byTooltip('移除离线设备'), findsNothing);
    expect(find.textContaining('已移除'), findsOneWidget);
    await tester.tap(find.text('添加'));
    await tester.pumpAndSettle();
    expect(calls.single.method, 'addDevice');
    expect(calls.single.arguments, {
      'id': 'new-123456', 'epoch': 7, 'revision': 3, 'lan_cert_fp': 'second',
    });
    await tester.tap(find.text('恢复'));
    await tester.pumpAndSettle();
    expect(calls.last.method, 'restoreDevice');
    expect(calls.last.arguments, {
      'id': 'old-123456', 'epoch': 7, 'revision': 3, 'lan_cert_fp': 'first',
    });
    expect(removed, isEmpty);
    expect(find.text('其他设备'), findsNothing);
    expect(find.byTooltip('编辑设备'), findsNWidgets(2));
  });

  testWidgets('Dev20 bootstrap, QR, refresh and pull use the same visible roster', (tester) async {
    final messenger = tester.binding.defaultBinaryMessenger;
    final roster = [
      {...old, 'visible': true},
      {...other, 'removed': true, 'online': true},
      for (var i = 0; i < 4; i++) {...other, 'device_id': 'old-$i', 'visible': false},
    ];
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method == 'getCachedDevices') return roster;
      return {'ok': true, 'devices': roster};
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    final boot = await NativeBridge.getBootstrapState();
    final pair = await NativeBridge.parseAndApplyPairingUri('airclip://pair?token=fixture');
    final probe = await NativeBridge.probeAndRefreshDevices();
    final cached = await NativeBridge.getCachedDevices();
    for (final peers in [boot!.devices, pair.devices, probe.devices, cached]) {
      expect(peers.single.deviceId, 'old-123456');
    }
  });

  test('Dev20 probe excludes removed and other rows, even with online or default flags', () {
    final result = ProbeSummary.fromMap({
      'devices': [
        {...old, 'removed': true, 'online': true, 'default_pull_source': true},
        {...other, 'visible': false},
        {...other, 'device_id': 'paired'},
      ],
    });
    expect(result.devices.single.deviceId, 'paired');
  });

  test('only the removed ID leaves the cached route list', () {
    final initial = RoutePanel.state.value;
    addTearDown(() => RoutePanel.state.value = initial);
    RoutePanel.state.value = const {
      'rows': {'old-123456': old, 'new-123456': other},
    };
    RoutePanel.removeLocalRow('old-123456');
    expect(RoutePanel.row('old-123456'), isEmpty);
    expect(RoutePanel.row('new-123456'), other);
  });
}
