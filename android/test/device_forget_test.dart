import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/devices_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const channel = MethodChannel('com.airclip/native');
  const old = {
    'device_id': 'old-123456',
    'name': 'Xiaomi 24129PN74C',
    'platform': 'android',
    'epoch': 4,
    'revision': 3,
    'snapshot': 2,
    'lan_cert_fp': 'aa',
    'visible': false,
  };
  final local = DateTime(2025, 12, 20, 8, 6);
  final seen = local.millisecondsSinceEpoch ~/ 1000;

  test('last observation uses local calendar, valid Unix seconds and live status', () {
    String label(Object? value, {bool online = false, DateTime? now}) {
      final peer = DeviceInfo.fromMap({
        ...old,
        'last_seen': value,
        'online': online,
      });
      return devicePresenceLabel(peer, now: now ?? DateTime(2025, 12, 21));
    }

    expect(label(seen), '最后在线 12 月 20 日 08:06');
    expect(label(seen, now: DateTime(2026)), '最后在线 2025 年 12 月 20 日 08:06');
    expect(label(null, online: true), '在线');
    for (final value in [null, 0, -4, 'bad', 1, double.nan, seen * 1000]) {
      expect(label(value), '时间未知');
    }
  });

  for (final restored in [false, true]) {
    testWidgets('delete one offline ${restored ? 'removed' : 'other'} device locally', (tester) async {
      final rows = [
        {...old, 'removed': restored, 'last_seen': seen},
        {...old, 'device_id': 'new-123456', 'lan_cert_fp': 'bb'},
        {...old, 'device_id': 'current', 'visible': true, 'last_seen': seen},
      ];
      final calls = <MethodCall>[];
      final removed = <String>[];
      final messenger = tester.binding.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(channel, (call) async {
        if (call.method == 'managedDevices') return rows;
        calls.add(call);
        rows.removeWhere((row) => row['device_id'] == call.arguments['id']);
        return true;
      });
      addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
      await tester.pumpWidget(MaterialApp(home: DevicesPage(onRemoved: removed.add)));
      await tester.pumpAndSettle();
      expect(find.textContaining('最后在线'), findsNWidgets(2));
      expect(find.textContaining('时间未知'), findsOneWidget);
      final target = find.byKey(const ValueKey('old-123456'));
      final button = find.descendant(of: target, matching: find.text('删除'));
      await tester.tap(button);
      await tester.pumpAndSettle();
      expect(find.textContaining('设备 ID：old-123456'), findsOneWidget);
      expect(find.textContaining('不影响服务器和其他设备'), findsOneWidget);
      await tester.tap(find.text('取消'));
      await tester.pumpAndSettle();
      expect(calls, isEmpty);
      await tester.tap(button);
      await tester.pumpAndSettle();
      await tester.tap(find.text('确认删除'));
      await tester.pumpAndSettle();
      expect(calls.single.method, 'forgetOtherDevice');
      expect(calls.single.arguments, {
        'id': 'old-123456',
        'epoch': 4,
        'revision': 3,
        'snapshot': 2,
        'lan_cert_fp': 'aa',
        'removed': restored,
      });
      expect(removed, ['old-123456']);
      expect(target, findsNothing);
      expect(find.byKey(const ValueKey('new-123456')), findsOneWidget);
    });
  }

  testWidgets('a peer coming online during confirmation stays in the list', (tester) async {
    var reachable = false;
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method == 'managedDevices') {
        return [{...old, 'removed': true, 'lan_reachable': reachable}];
      }
      reachable = true;
      return false;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    await tester.pumpWidget(const MaterialApp(home: DevicesPage()));
    await tester.pumpAndSettle();
    await tester.tap(find.text('删除'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('确认删除'));
    await tester.pumpAndSettle();
    expect(find.textContaining('未删除'), findsOneWidget);
    expect(find.text('删除'), findsNothing);
    expect(find.text('恢复'), findsOneWidget);
    expect(find.textContaining('在线'), findsOneWidget);
  });
}
