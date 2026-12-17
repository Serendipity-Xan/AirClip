import 'package:airclip/widgets/transfer_tasks.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('refresh manually, disable in-flight items, confirm one revoke', (
    tester,
  ) async {
    const channel = MethodChannel('com.airclip/native');
    final messenger = tester.binding.defaultBinaryMessenger;
    final requests = <String?>[];
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method != 'outgoing') return [];
      requests.add(call.arguments?['transfer_id'] as String?);
      return [
        for (final name in ['a', 'b'])
          {'id': name, 'name': name, 'expires': 1800000000, 'in_flight': name == 'a'},
      ];
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    await tester.pumpWidget(const MaterialApp(home: Scaffold(body: TransferTasks())));
    await tester.pump(const Duration(seconds: 10));
    expect(requests, isEmpty);
    await tester.tap(find.byTooltip('刷新发出暂存'));
    await tester.pumpAndSettle();
    expect(requests, [null]);
    expect(find.text('领取中'), findsOneWidget);
    await tester.tap(find.text('撤回'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('取消'));
    await tester.pumpAndSettle();
    expect(requests, [null]);
    await tester.tap(find.text('撤回'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('确认撤回'));
    await tester.pumpAndSettle();
    expect(requests, [null, 'b', null]);
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
