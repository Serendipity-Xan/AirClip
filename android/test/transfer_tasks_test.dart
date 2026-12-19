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

  const gap = {
    'id': 'gap:abc',
    'gap': true,
    'gapOnline': true,
    'batch': 'file',
    'index': 6,
    'total': 10,
    'name': '等待第 7 项',
    'peer': 'PC',
    'sending': false,
    'size': 0,
    'bytes': 0,
    'route': 'lan',
    'state': 'running',
  };
  final received = [
    for (var i = 0; i < 6; i++)
      {
        ...task,
        'id': 'file:$i',
        'index': i,
        'total': 10,
        'name': 'received$i.zip',
        'bytes': 100,
        'route': 'lan',
        'sending': false,
        'state': 'done',
      },
  ];

  testWidgets('LAN gap stays one batch; control only current gap IDs', (
    tester,
  ) async {
    final rows = [
      ...received,
      gap,
      {...gap, 'batch': 'other', 'id': 'gap:def'},
    ];
    final commands = mockTasks(rows);
    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: TransferTasks(sending: false))),
    );
    await tester.pumpAndSettle();
    expect(find.text('2 个批次'), findsOneWidget);
    final batch = find.text('10 个文件 · 已完成 6 项');
    expect(batch, findsNWidgets(2));
    expect(find.text('100%'), findsNothing);
    expect(find.textContaining('未知大小'), findsNothing);
    expect(find.textContaining('gap:'), findsNothing);
    for (final bar in tester.widgetList<LinearProgressIndicator>(
      find.byType(LinearProgressIndicator),
    )) {
      expect(bar.value, .6);
    }
    await tester.longPress(batch.first);
    await tester.pump();
    expect(find.text('已选 1'), findsOneWidget);
    await tester.tap(find.byTooltip('继续'));
    await tester.pump();
    expect(commands, isEmpty);
    await tester.tap(find.text('全选'));
    await tester.pump();
    expect(find.text('已选 2'), findsOneWidget);
    await tester.tap(find.byTooltip('暂停'));
    await tester.pumpAndSettle();
    expect(commands.single.arguments, {
      'ids': ['gap:abc', 'gap:def'],
      'whole': true,
      'state': 'paused',
    });
    rows.removeLast();
    rows.last = {...gap, 'remote': true, 'canResumePeer': true};
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    await tester.drag(batch, const Offset(-180, 0));
    await tester.pumpAndSettle();
    expect(find.text('对方已暂停'), findsOneWidget);
    await tester.tap(find.text('全部继续'));
    await tester.pumpAndSettle();
    expect(commands.last.arguments, {
      'ids': ['gap:abc'],
      'whole': true,
      'state': 'running',
    });
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('Gap detail keeps finished files separate and confirms cancel', (
    tester,
  ) async {
    final rows = [...received, gap];
    final commands = mockTasks(rows);
    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: TransferTasks(sending: false))),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('等待第 7 项'));
    await tester.pumpAndSettle();
    expect(find.text('等待第 7 项 · 共 10 项'), findsOneWidget);
    expect(find.text('1 个文件'), findsNothing);
    expect(find.text('全选'), findsNothing);
    await tester.tap(find.text('已完成 · 6'));
    await tester.pumpAndSettle();
    expect(find.text('received0.zip'), findsOneWidget);
    expect(find.textContaining('等待第 7 项'), findsOneWidget);
    rows.last = {...gap, 'state': 'paused'};
    await tester.tap(find.byTooltip('全部暂停'));
    await tester.pumpAndSettle();
    expect(commands.single.arguments, {
      'ids': ['gap:abc'],
      'whole': true,
      'state': 'paused',
    });
    rows.last = {...gap, 'remote': true, 'canResumePeer': false};
    await tester.tap(find.byTooltip('全部继续'));
    await tester.pumpAndSettle();
    expect(commands.last.arguments['state'], 'running');
    expect(find.byTooltip('全部继续'), findsNothing);
    await tester.tap(find.byTooltip('取消剩余传输'));
    await tester.pumpAndSettle();
    expect(find.text('停止所选批次的剩余传输？'), findsOneWidget);
    await tester.tap(find.text('返回'));
    await tester.pumpAndSettle();
    expect(commands, hasLength(2));
    await tester.tap(find.byTooltip('取消剩余传输'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('确认删除'));
    await tester.pumpAndSettle();
    expect(commands.last.arguments, {
      'ids': ['gap:abc'],
      'whole': true,
      'state': 'cancelled',
    });
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('Send gap keeps real bytes and resumes only the live gate', (
    tester,
  ) async {
    final next = {
      ...task,
      'total': 3,
      'id': 'file:1',
      'index': 1,
      'route': 'lan',
      'bytes': 0,
      'sendGap': true,
      'gapOnline': true,
      'remote': true,
      'canResumePeer': true,
    };
    final rows = [
      {...task, 'total': 3, 'state': 'done', 'bytes': 100},
      {...task, 'total': 3, 'id': 'file:2', 'bytes': 0, 'size': 200},
      next,
    ];
    final commands = mockTasks(rows);
    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: TransferTasks(sending: true))),
    );
    await tester.pumpAndSettle();
    final batch = find.text('3 个文件 · 已完成 1 项');
    expect(find.text('25%'), findsOneWidget);
    expect(find.textContaining('对方已暂停'), findsOneWidget);
    await tester.drag(batch, const Offset(-180, 0));
    await tester.pumpAndSettle();
    await tester.tap(find.text('全部继续'));
    await tester.pumpAndSettle();
    expect(commands.single.arguments, {
      'ids': ['file:1'],
      'state': 'running',
      'whole': true,
    });
    rows.last = {...next, 'gapOnline': false, 'state': 'paused'};
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(find.text('等待重新连接后再继续'), findsOneWidget);
    await tester.tap(find.text('全选'));
    await tester.pump();
    await tester.tap(find.byTooltip('继续'));
    await tester.pump();
    expect(commands, hasLength(1));
    rows.last = {...next, 'state': 'paused', 'remote': false};
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(commands, hasLength(1));
    await tester.tap(find.byTooltip('继续'));
    await tester.pumpAndSettle();
    expect(commands, hasLength(2));
    expect(commands.last.arguments['ids'], ['file:1']);
    await tester.tap(find.text('全选'));
    await tester.pump();
    await tester.tap(find.byTooltip('暂停'));
    await tester.pumpAndSettle();
    expect(commands.last.arguments['ids'], ['file:2', 'file:1']);
    expect(commands.last.arguments['state'], 'paused');
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('Next file takes over batch selection without partial 100%', (
    tester,
  ) async {
    final rows = [...received, gap];
    final commands = mockTasks(rows);
    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: TransferTasks(sending: false))),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('全选'));
    await tester.pump();
    rows.last = {
      ...received.last,
      'id': 'file:6',
      'index': 6,
      'name': 'next.zip',
      'state': 'running',
    };
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(find.text('100%'), findsNothing);
    expect(find.text('等待第 7 项'), findsNothing);
    expect(find.text('已选 1'), findsOneWidget);
    await tester.tap(find.byTooltip('暂停'));
    await tester.pumpAndSettle();
    expect(commands.single.arguments['ids'], ['file:6']);
    await tester.pumpWidget(const SizedBox.shrink());
  });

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
          onRemoved: (_) {},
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
