import 'package:airclip/main.dart';
import 'package:airclip/pages/devices_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const channel = MethodChannel('com.airclip/native');
  const events = MethodChannel('com.airclip/events');
  const a = {
    'device_id': 'first-123456', 'name': 'Same', 'epoch': 3, 'revision': 4,
    'lan_cert_fp': 'fp1', 'default_pull_source': true, 'online': false,
  };
  const b = {
    'name': 'Same', 'epoch': 3, 'revision': 4,
    'device_id': 'second-123456', 'lan_cert_fp': 'fp2',
    'default_pull_source': false, 'online': true,
  };
  const config = {'token': 'fixture', 'device_id': 'local', 'default_target_id': 'second-123456'};
  final calls = <MethodCall>[];
  final devices = <Map<String, Object>>[];
  Iterable<MethodCall> getCalls(String name) => calls.where((c) => c.method == name);
  Iterable<String> targets() => getCalls('pullClipboardFromPc').map((c) => c.arguments['target_device_id'] as String);
  Finder row(String id) => find.byKey(ValueKey('target:$id'));
  Future<void> tap(WidgetTester t, Finder finder) async {
    await t.tap(finder);
    await t.pumpAndSettle();
  }

  Future<void> open(WidgetTester t, {bool failed = false, bool details = false,
      List<Map<String, Object>> rows = const [a, b]}) async {
    calls.clear();
    devices..clear()..addAll(rows);
    final messenger = t.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(events, (_) async => null);
    messenger.setMockMethodCallHandler(channel, (call) async {
      calls.add(call);
      switch (call.method) {
        case 'getBootstrapState': return {'config': config, 'devices': devices};
        case 'getConfig': return config;
        case 'managedDevices':
        case 'getCachedDevices': return devices;
        case 'probeAndRefreshDevices': return {'devices': devices};
        case 'setDefaultPullSource':
          for (var i = 0; i < devices.length; ++i) {
            devices[i] = {...devices[i], 'default_pull_source': call.arguments['enabled'] == true &&
                call.arguments['target_device_id'] == devices[i]['device_id']};
          }
          return true;
        case 'checkPullSources': return '无在线设备';
        case 'pullClipboardFromPc':
          return failed ? {'ok': false, 'kind': 'unreachable', 'message': '所选来源不可达'}
              : {'ok': true, 'kind': 'empty', 'message': '已核实'};
        default: return null;
      }
    });
    addTearDown(() {
      messenger.setMockMethodCallHandler(channel, null);
      messenger.setMockMethodCallHandler(events, null);
      t.view.resetPhysicalSize();
      t.view.resetDevicePixelRatio();
    });
    t.view.physicalSize = const Size(440, 1050);
    t.view.devicePixelRatio = 1;
    await t.pumpWidget(details ? MaterialApp(home: DevicesPage(onPull: (peer) async {
      calls.add(MethodCall('detail', peer.deviceId));
    })) : const AirClipApp());
    await t.pumpAndSettle();
  }

  testWidgets('Dev18 default first, no retry when recovered, manual failure is terminal', (t) async {
    await open(t, failed: true);
    expect(find.text('默认 · Same'), findsOneWidget);
    await tap(t, find.text('拉取剪贴板'));
    expect(targets(), ['first-123456']);
    expect(getCalls('pullClipboardFromPc').single.arguments['automatic'], true);
    expect(t.widget<CheckboxListTile>(find.byType(CheckboxListTile)).value, false);
    devices[0] = {...a, 'online': true};
    await t.pump(const Duration(seconds: 16));
    await t.pump();
    expect(targets(), ['first-123456']);
    await tap(t, row('second-123456'));
    expect(targets(), ['first-123456', 'second-123456']);
    expect(getCalls('pullClipboardFromPc').last.arguments['automatic'], isNull);
    expect(getCalls('setDefaultPullSource'), isEmpty);
    expect(find.text('选择剪贴板来源'), findsNothing);
    expect(getCalls('saveConfig'), isEmpty);
  });

  testWidgets('Dev18 explicit arrow and opt-in only update pull preference', (t) async {
    await open(t);
    await tap(t, find.byTooltip('临时选择拉取来源'));
    expect(targets(), isEmpty);
    await tap(t, find.text('本次选择设置为默认拉取来源'));
    await tap(t, row('second-123456'));
    expect(getCalls('setDefaultPullSource').single.arguments, {
      'target_device_id': 'second-123456', 'epoch': 3, 'revision': 4, 'lan_cert_fp': 'fp2', 'enabled': true,
    });
    await tap(t, find.text('拉取剪贴板'));
    expect(targets(), ['second-123456', 'second-123456']);
    expect(getCalls('saveConfig'), isEmpty);
  });

  testWidgets('Dev18 no online device stops automatic entry only', (t) async {
    await open(t, failed: true, rows: [{...a, 'default_pull_source': false}, {...b, 'online': false}]);
    await tap(t, find.text('拉取剪贴板'));
    expect(find.text('无在线设备'), findsOneWidget);
    expect(find.text('选择剪贴板来源'), findsNothing);
    expect(targets(), isEmpty);
    await tap(t, find.byTooltip('临时选择拉取来源'));
    await tap(t, row('first-123456'));
    expect(targets(), ['first-123456']);
    await t.pump(const Duration(seconds: 16));
    expect(targets(), ['first-123456']);
  });

  testWidgets('Dev18 blocked source and replaced identity cannot dispatch', (t) async {
    await open(t, rows: [{...a, 'pull_restriction': '权限不足'}, b]);
    await tap(t, find.text('拉取剪贴板'));
    expect(t.widget<ListTile>(row('first-123456')).enabled, false);
    devices[1] = {...b, 'lan_cert_fp': 'changed'};
    await t.pump(const Duration(seconds: 3));
    await t.pump();
    expect(t.widget<ListTile>(row('second-123456')).enabled, false);
    await tap(t, find.text('取消'));
    expect(targets(), isEmpty);
  });

  testWidgets('Dev18 detail pulls only that device and can clear default', (t) async {
    await open(t, details: true);
    await tap(t, find.byKey(const ValueKey('second-123456')));
    await tap(t, find.text('从此设备拉取剪贴板'));
    expect(getCalls('detail').single.arguments, 'second-123456');
    expect(getCalls('setDefaultPullSource'), isEmpty);
    await tap(t, find.byKey(const ValueKey('first-123456')));
    await tap(t, find.text('取消默认拉取来源'));
    expect(getCalls('setDefaultPullSource').single.arguments['enabled'], false);
    expect(getCalls('detail'), hasLength(1));
  });
}
