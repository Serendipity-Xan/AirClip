import 'package:airclip/widgets/transfer_tasks.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('remote pause only offers explicit resume on negotiated LAN', (
    tester,
  ) async {
    const bridge = MethodChannel('com.airclip/native');
    final messenger = tester.binding.defaultBinaryMessenger;
    final commands = <dynamic>[];
    var supported = false;
    messenger.setMockMethodCallHandler(bridge, (call) async {
      if (call.method == 'controlTransfers') commands.add(call.arguments);
      if (call.method != 'transferTasks') return null;
      return [
        {
          'id': 'fixture:0',
          'batch': 'fixture',
          'index': 0,
          'total': 1,
          'state': 'running',
          'remote': true,
          'canResumePeer': supported,
          'route': 'lan',
          'sending': false,
          'peer': 'PC',
          'name': 'sample.mp4',
          'bytes': 10,
          'size': 50,
          'speed': 0,
        },
      ];
    });
    addTearDown(() => messenger.setMockMethodCallHandler(bridge, null));
    await tester.pumpWidget(
      const MaterialApp(
        home: Scaffold(body: TransferTasks(batch: 'fixture')),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('暂停'), findsOneWidget);
    supported = true;
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    await tester.tap(find.text('sample.mp4'));
    await tester.pumpAndSettle();
    expect(commands, isEmpty);
    await tester.tap(find.text('继续'));
    await tester.pumpAndSettle();
    expect(commands, [
      {
        'ids': ['fixture:0'],
        'whole': false,
        'state': 'running',
      },
    ]);
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
