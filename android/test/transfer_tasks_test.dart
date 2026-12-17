import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:airclip/widgets/transfer_tasks.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const task = {
    'id': 'file:0',
    'batch': 'file',
    'total': 1,
    'name': 'archive.zip',
    'peer': 'PC',
    'sending': true,
    'size': 100,
    'bytes': 46,
    'route': 'stream',
    'state': 'running',
  };
  List<MethodCall> mockTasks(List<Map<String, Object>> tasks) {
    const channel = MethodChannel('com.airclip/native');
    final messenger =
        TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
    final commands = <MethodCall>[];
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method == 'transferTasks') return tasks;
      if (call.method == 'outgoing') return [];
      commands.add(call);
      return true;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    return commands;
  }

  testWidgets(
    'Failed file shows both reasons and limits actions to this file',
    (tester) async {
      final rows = [
        {
          ...task,
          'state': 'failed',
          'error': '连接中断',
          'fallback': 'P2P 超时',
          'canRetry': true,
        },
      ];
      final commands = mockTasks(rows);
      await tester.pumpWidget(
        const MaterialApp(home: Scaffold(body: TransferTasks())),
      );
      await tester.pump();
      expect(find.textContaining('公网中转'), findsOneWidget);
      expect(find.textContaining('回退原因 · P2P 超时'), findsOneWidget);
      expect(find.text('连接中断'), findsOneWidget);
      await tester.tap(find.text('重试'));
      await tester.pump();
      expect(commands.last.arguments['state'], 'retry');
      expect(commands.last.arguments['ids'], ['file:0']);
      rows.single['canRetry'] = false;
      await tester.pump(const Duration(milliseconds: 400));
      await tester.pump();
      expect(find.text('重试'), findsNothing);
      await tester.tap(find.text('忽略'));
      await tester.pump();
      expect(commands.last.arguments['state'], 'dismiss');
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets(
    'Paused LAN task keeps progress and status next to an active P2P task',
    (tester) async {
      final commands = mockTasks([
        {...task, 'state': 'paused', 'route': 'lan', 'note': '等待连接'},
        {...task, 'batch': 'other', 'id': 'other:0', 'route': 'p2p'},
      ]);
      await tester.pumpWidget(
        const MaterialApp(home: Scaffold(body: TransferTasks())),
      );
      await tester.pump();
      expect(find.textContaining('已暂停'), findsOneWidget);
      expect(find.text('等待连接'), findsOneWidget);
      expect(find.textContaining('局域网直连'), findsOneWidget);
      expect(find.textContaining('P2P 直连'), findsOneWidget);
      expect(find.text('46%'), findsNWidgets(2));
      expect(commands, isEmpty);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets('Saved file on a retired route can still be opened', (
    tester,
  ) async {
    final record = TransferRecord.fromMap({
      'route': 'legacy',
      'direction': 'received',
      'summary': 'archive.zip',
      'saved_uri': 'content://archive',
      'legacy_flag': true,
    });
    String? opened;
    await tester.pumpWidget(
      MaterialApp(
        home: HistoryPage(
          records: [record],
          onRefresh: () async {},
          onClear: () {},
          onCopyText: (_) {},
          onOpenUri: (uri, kind, filename) => opened = uri,
        ),
      ),
    );
    await tester.tap(find.text('已接收'));
    await tester.pumpAndSettle();
    expect(find.text('已完成'), findsOneWidget);
    expect(find.text('失败'), findsNothing);
    await tester.tap(find.text('archive.zip'));
    await tester.pumpAndSettle();
    expect(opened, 'content://archive');
  });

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
