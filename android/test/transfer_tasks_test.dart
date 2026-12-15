import 'package:airclip/widgets/transfer_tasks.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets(
    'Batch groups files, exposes pause and drill-down, supports selective controls',
    (tester) async {
      const channel = MethodChannel('com.airclip/native');
      final messenger =
          TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
      final commands = <MethodCall>[];
      messenger.setMockMethodCallHandler(channel, (call) async {
        if (call.method == 'transferTasks') {
          return [
            for (var i = 0; i < 2; i++)
              {
                'id': 'one:$i',
                'batch': 'one',
                'total': 2,
                'name': 'test$i.bin',
                'peer': 'AirClip',
                'sending': true,
                'size': 100,
                'bytes': 50,
                'speed': 0,
                'remote': false,
                'state': 'running',
              },
          ];
        }
        if (call.method == 'outgoing') return [];
        commands.add(call);
        return true;
      });
      addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
      tester.view.physicalSize = const Size(340, 760);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      await tester.pumpWidget(
        const MaterialApp(home: Scaffold(body: TransferTasks())),
      );
      await tester.pump();
      final batch = find.textContaining('2 个文件');
      expect(batch, findsOneWidget);
      await tester.drag(batch, const Offset(-180, 0));
      await tester.pumpAndSettle();
      await tester.tap(find.text('全部暂停'));
      await tester.pumpAndSettle();
      expect(commands.last.arguments['ids'], ['one:0', 'one:1']);
      expect(commands.last.arguments['state'], 'paused');
      await tester.tap(batch);
      await tester.pumpAndSettle();
      expect(find.text('test0.bin'), findsOneWidget);
      await tester.longPress(find.text('test0.bin'));
      await tester.pump();
      await tester.tap(find.byTooltip('暂停'));
      await tester.pump();
      expect(commands.last.arguments['ids'], ['one:0']);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );
}
