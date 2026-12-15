import 'dart:async';
import 'dart:collection';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../models/airclip_models.dart';
import '../services/native_bridge.dart';
import '../theme/airclip_theme.dart';
import '../widgets/fl_card.dart';

class MediaPickerPage extends StatefulWidget {
  const MediaPickerPage({
    super.key,
    this.targetName,
    required this.onFallbackSystemPicker,
  });

  final String? targetName;
  final VoidCallback onFallbackSystemPicker;

  @override
  State<MediaPickerPage> createState() => _MediaPickerPageState();
}

class _MediaPickerPageState extends State<MediaPickerPage> {
  static const int _pageSize = 80;
  static const int _maxThumbCacheEntries = 250;
  static const int _maxConcurrentThumbLoads = 6;

  final ScrollController _scrollController = ScrollController();

  // Selection state preserved across album & filter switches (insertion-ordered).
  final LinkedHashMap<String, MediaItemInfo> _selectedByUri =
      LinkedHashMap<String, MediaItemInfo>();

  // Lightweight LRU thumbnail memory cache (max 250 entries).
  final LinkedHashMap<String, Uint8List> _thumbCache =
      LinkedHashMap<String, Uint8List>();
  final Set<String> _thumbFailed = <String>{};
  final Map<String, Future<Uint8List?>> _inFlightThumbs =
      <String, Future<Uint8List?>>{};
  int _activeThumbLoads = 0;
  final Queue<Completer<void>> _thumbWaiters = Queue<Completer<void>>();

  bool _checkingPermission = true;
  bool _permissionGranted = false;
  bool _permissionPartial = false;
  bool _requestingPermission = false;

  String _filter = 'all'; // 'all' | 'image' | 'video'
  String _selectedBucketId = '__all__';
  List<MediaBucketInfo> _buckets = const [];
  List<MediaItemInfo> _items = const [];

  bool _loadingInitial = false;
  bool _loadingMore = false;
  bool _hasMore = true;
  bool _bucketSheetOpen = false;
  String? _errorMessage;

  int _loadEpoch = 0;

  @override
  void initState() {
    super.initState();
    _scrollController.addListener(_onScroll);
    // Let the route slide-in transition complete cleanly before MediaStore queries start.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      Future<void>.delayed(const Duration(milliseconds: 120), () {
        if (mounted) unawaited(_initPermissionAndLoad());
      });
    });
  }

  @override
  void dispose() {
    _scrollController.removeListener(_onScroll);
    _scrollController.dispose();
    while (_thumbWaiters.isNotEmpty) {
      final waiter = _thumbWaiters.removeFirst();
      if (!waiter.isCompleted) waiter.complete();
    }
    super.dispose();
  }

  MediaBucketInfo get _currentBucket {
    for (final bucket in _buckets) {
      if (bucket.id == _selectedBucketId) return bucket;
    }
    if (_buckets.isNotEmpty) return _buckets.first;
    final defaultLabel = switch (_filter) {
      'image' => '全部图片',
      'video' => '全部视频',
      _ => '全部照片与视频',
    };
    return MediaBucketInfo(
      id: '__all__',
      name: defaultLabel,
      count: 0,
      coverId: 0,
      coverKind: _filter == 'video' ? 'video' : 'image',
    );
  }

  int get _selectedTotalBytes {
    var total = 0;
    for (final item in _selectedByUri.values) {
      total += item.size;
    }
    return total;
  }

  int _selectionIndexFor(String uri) {
    var index = 1;
    for (final key in _selectedByUri.keys) {
      if (key == uri) return index;
      index += 1;
    }
    return 0;
  }

  void _onScroll() {
    if (_loadingInitial || _loadingMore || !_hasMore || !_permissionGranted) {
      return;
    }
    if (!_scrollController.hasClients) return;
    final pos = _scrollController.position;
    if (pos.pixels >= pos.maxScrollExtent - 640) {
      unawaited(_loadMoreItems());
    }
  }

  Future<void> _initPermissionAndLoad() async {
    setState(() {
      _checkingPermission = true;
      _errorMessage = null;
    });
    try {
      final perm = await NativeBridge.checkMediaPermission();
      if (!mounted) return;
      final granted = (perm['granted'] as bool?) ?? false;
      final partial = (perm['partial'] as bool?) ?? false;
      setState(() {
        _checkingPermission = false;
        _permissionGranted = granted;
        _permissionPartial = partial;
      });
      if (granted) {
        await _reloadBucketsAndMedia(keepBucketIfPresent: true);
      }
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _checkingPermission = false;
        _permissionGranted = false;
        _permissionPartial = false;
        _errorMessage = '检查相册权限失败：$e';
      });
    }
  }

  Future<void> _requestPermission() async {
    if (_requestingPermission) return;
    setState(() => _requestingPermission = true);
    try {
      final perm = await NativeBridge.requestMediaPermission();
      if (!mounted) return;
      final granted = (perm['granted'] as bool?) ?? false;
      final partial = (perm['partial'] as bool?) ?? false;
      setState(() {
        _permissionGranted = granted;
        _permissionPartial = partial;
        _checkingPermission = false;
      });
      if (granted) {
        await _reloadBucketsAndMedia(keepBucketIfPresent: true);
      } else {
        ScaffoldMessenger.of(context).showSnackBar(
          const SnackBar(
            content: Text('未获得相册权限，可在系统设置中开启或直接使用系统选择器'),
          ),
        );
      }
    } catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text('请求相册权限失败：$e')),
      );
    } finally {
      if (mounted) {
        setState(() => _requestingPermission = false);
      }
    }
  }

  Future<void> _reloadBucketsAndMedia({
    required bool keepBucketIfPresent,
  }) async {
    final epoch = ++_loadEpoch;
    setState(() {
      _loadingInitial = true;
      _loadingMore = false;
      _errorMessage = null;
    });

    try {
      final buckets = await NativeBridge.listMediaBuckets(filter: _filter);
      if (!mounted || epoch != _loadEpoch) return;

      var targetBucketId = '__all__';
      if (keepBucketIfPresent &&
          buckets.any((b) => b.id == _selectedBucketId)) {
        targetBucketId = _selectedBucketId;
      } else if (buckets.isNotEmpty) {
        targetBucketId = buckets.first.id;
      }

      final items = await NativeBridge.listMediaItems(
        bucketId: targetBucketId,
        filter: _filter,
        offset: 0,
        limit: _pageSize,
      );
      if (!mounted || epoch != _loadEpoch) return;

      setState(() {
        _buckets = buckets;
        _selectedBucketId = targetBucketId;
        _items = items;
        _hasMore = items.length >= _pageSize;
        _loadingInitial = false;
      });
      if (_scrollController.hasClients) {
        _scrollController.jumpTo(0);
      }
    } catch (e) {
      if (!mounted || epoch != _loadEpoch) return;
      setState(() {
        _loadingInitial = false;
        _errorMessage = '读取相册失败：$e';
      });
    }
  }

  Future<void> _selectBucket(String bucketId) async {
    if (bucketId == _selectedBucketId && _items.isNotEmpty) return;
    final epoch = ++_loadEpoch;
    setState(() {
      _selectedBucketId = bucketId;
      _loadingInitial = true;
      _loadingMore = false;
      _errorMessage = null;
    });

    try {
      final items = await NativeBridge.listMediaItems(
        bucketId: bucketId,
        filter: _filter,
        offset: 0,
        limit: _pageSize,
      );
      if (!mounted || epoch != _loadEpoch) return;

      setState(() {
        _items = items;
        _hasMore = items.length >= _pageSize;
        _loadingInitial = false;
      });
      if (_scrollController.hasClients) {
        _scrollController.jumpTo(0);
      }
    } catch (e) {
      if (!mounted || epoch != _loadEpoch) return;
      setState(() {
        _loadingInitial = false;
        _errorMessage = '加载相册内容失败：$e';
      });
    }
  }

  Future<void> _loadMoreItems() async {
    if (_loadingMore || !_hasMore) return;
    final epoch = _loadEpoch;
    setState(() => _loadingMore = true);
    try {
      final next = await NativeBridge.listMediaItems(
        bucketId: _selectedBucketId,
        filter: _filter,
        offset: _items.length,
        limit: _pageSize,
      );
      if (!mounted || epoch != _loadEpoch) return;

      final existingUris = _items.map((e) => e.uri).toSet();
      final deduped = next.where((e) => existingUris.add(e.uri)).toList();

      setState(() {
        _items = [..._items, ...deduped];
        _hasMore = next.length >= _pageSize;
        _loadingMore = false;
      });
    } catch (_) {
      if (!mounted || epoch != _loadEpoch) return;
      setState(() => _loadingMore = false);
    }
  }

  void _onFilterChanged(String nextFilter) {
    if (nextFilter == _filter) return;
    unawaited(HapticFeedback.selectionClick());
    setState(() => _filter = nextFilter);
    if (_permissionGranted) {
      unawaited(_reloadBucketsAndMedia(keepBucketIfPresent: true));
    }
  }

  void _toggleSelection(MediaItemInfo item) {
    if (item.uri.isEmpty) return;
    unawaited(HapticFeedback.selectionClick());
    setState(() {
      if (_selectedByUri.containsKey(item.uri)) {
        _selectedByUri.remove(item.uri);
      } else {
        _selectedByUri[item.uri] = item;
      }
    });
  }

  void _clearSelections() {
    if (_selectedByUri.isEmpty) return;
    unawaited(HapticFeedback.selectionClick());
    setState(() => _selectedByUri.clear());
  }

  void _confirmSend() {
    if (_selectedByUri.isEmpty) return;
    final uris = _selectedByUri.keys.toList(growable: false);
    Navigator.of(context).pop<List<String>>(uris);
  }

  void _openSystemPickerFallback() {
    Navigator.of(context).pop();
    widget.onFallbackSystemPicker();
  }

  Uint8List? _peekThumb(int id, String kind, {int size = 256}) {
    final key = '$kind:$id:$size';
    final cached = _thumbCache.remove(key);
    if (cached != null) {
      _thumbCache[key] = cached;
    }
    return cached;
  }

  Future<Uint8List?> _loadThumb(int id, String kind, {int size = 256}) {
    if (id <= 0) return Future<Uint8List?>.value(null);
    final key = '$kind:$id:$size';
    final cached = _peekThumb(id, kind, size: size);
    if (cached != null) return Future<Uint8List?>.value(cached);
    if (_thumbFailed.contains(key)) return Future<Uint8List?>.value(null);
    final existing = _inFlightThumbs[key];
    if (existing != null) return existing;

    final future = _fetchThumbQueued(id, kind, size, key);
    _inFlightThumbs[key] = future;
    return future;
  }

  Future<Uint8List?> _fetchThumbQueued(
    int id,
    String kind,
    int size,
    String key,
  ) async {
    if (_activeThumbLoads >= _maxConcurrentThumbLoads) {
      final waiter = Completer<void>();
      _thumbWaiters.add(waiter);
      await waiter.future;
    }
    if (!mounted) {
      _inFlightThumbs.remove(key);
      return null;
    }
    _activeThumbLoads += 1;
    try {
      final bytes = await NativeBridge.getMediaThumbnail(
        id: id,
        kind: kind,
        size: size,
      );
      if (bytes != null && bytes.isNotEmpty) {
        _thumbCache.remove(key);
        _thumbCache[key] = bytes;
        while (_thumbCache.length > _maxThumbCacheEntries) {
          _thumbCache.remove(_thumbCache.keys.first);
        }
        return bytes;
      } else {
        if (_thumbFailed.length > 500) {
          _thumbFailed.clear();
        }
        _thumbFailed.add(key);
        return null;
      }
    } catch (_) {
      return null;
    } finally {
      _activeThumbLoads -= 1;
      _inFlightThumbs.remove(key);
      if (_thumbWaiters.isNotEmpty) {
        final next = _thumbWaiters.removeFirst();
        if (!next.isCompleted) next.complete();
      }
    }
  }

  Future<void> _openBucketSheet() async {
    if (!_permissionGranted || _buckets.isEmpty) return;
    setState(() => _bucketSheetOpen = true);
    final pickedId = await showModalBottomSheet<String>(
      context: context,
      isScrollControlled: true,
      useSafeArea: true,
      backgroundColor: Colors.transparent,
      builder: (sheetCtx) {
        return _BucketPickerSheet(
          buckets: _buckets,
          selectedBucketId: _selectedBucketId,
          peekThumb: (id, kind) => _peekThumb(id, kind, size: 160),
          loadThumb: (id, kind) => _loadThumb(id, kind, size: 160),
        );
      },
    );
    if (!mounted) return;
    setState(() => _bucketSheetOpen = false);
    if (pickedId != null && pickedId.isNotEmpty) {
      unawaited(_selectBucket(pickedId));
    }
  }

  Future<void> _showItemPreviewDialog(MediaItemInfo item) async {
    final isSelected = _selectedByUri.containsKey(item.uri);
    final previewThumb = _peekThumb(item.id, item.kind, size: 720) ??
        _peekThumb(item.id, item.kind, size: 256);

    final action = await showDialog<bool>(
      context: context,
      builder: (dCtx) {
        return _MediaPreviewDialog(
          item: item,
          initialBytes: previewThumb,
          isSelected: isSelected,
          loadHighRes: () => _loadThumb(item.id, item.kind, size: 720),
        );
      },
    );
    if (!mounted || action != true) return;
    _toggleSelection(item);
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final hasTarget =
        widget.targetName != null && widget.targetName!.trim().isNotEmpty;
    final cleanTarget = widget.targetName?.trim() ?? '';

    return Scaffold(
      appBar: AppBar(
        leading: IconButton(
          icon: const Icon(Icons.close_rounded),
          tooltip: '关闭',
          onPressed: () => Navigator.of(context).pop(),
        ),
        centerTitle: false,
        titleSpacing: 4,
        title: _permissionGranted
            ? _buildAlbumDropdownTrigger(scheme)
            : Text(
                hasTarget ? '发送到 $cleanTarget' : '选择图片或视频',
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: 18,
                  fontWeight: FontWeight.w700,
                  color: scheme.onSurface,
                ),
              ),
        actions: [
          IconButton(
            tooltip: '使用系统选择器',
            icon: const Icon(Icons.folder_open_rounded, size: 22),
            onPressed: _openSystemPickerFallback,
          ),
          const SizedBox(width: 4),
        ],
      ),
      body: _checkingPermission
          ? const Center(child: CircularProgressIndicator())
          : !_permissionGranted
              ? _buildPermissionPrompt(context)
              : Stack(
                  children: [
                    Column(
                      children: [
                        _buildFilterAndTargetBar(context, hasTarget, cleanTarget),
                        if (_permissionPartial) _buildPartialBanner(context),
                        Expanded(child: _buildGridContent(context)),
                      ],
                    ),
                    Positioned(
                      left: 0,
                      right: 0,
                      bottom: 0,
                      child: _buildBottomActionBar(context, hasTarget, cleanTarget),
                    ),
                  ],
                ),
    );
  }

  Widget _buildAlbumDropdownTrigger(ColorScheme scheme) {
    final bucket = _currentBucket;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    return Material(
      color: scheme.surfaceContainerHigh.withValues(alpha: isDark ? 0.9 : 0.85),
      borderRadius: BorderRadius.circular(999),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: _openBucketSheet,
        borderRadius: BorderRadius.circular(999),
        child: Container(
          constraints: const BoxConstraints(maxWidth: 230),
          padding: const EdgeInsets.fromLTRB(14, 7, 10, 7),
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(999),
            border: Border.all(
              color: scheme.outlineVariant.withValues(alpha: isDark ? 0.45 : 0.65),
            ),
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Flexible(
                child: Text(
                  bucket.name,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 15,
                    fontWeight: FontWeight.w700,
                    letterSpacing: -0.2,
                    color: scheme.onSurface,
                  ),
                ),
              ),
              if (bucket.count > 0) ...[
                const SizedBox(width: 5),
                Text(
                  '${bucket.count}',
                  style: TextStyle(
                    fontSize: 12,
                    fontWeight: FontWeight.w600,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
              ],
              const SizedBox(width: 2),
              AnimatedRotation(
                turns: _bucketSheetOpen ? 0.5 : 0.0,
                duration: const Duration(milliseconds: 220),
                curve: Curves.easeOutCubic,
                child: Icon(
                  Icons.keyboard_arrow_down_rounded,
                  size: 20,
                  color: scheme.onSurfaceVariant,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  Widget _buildFilterAndTargetBar(
    BuildContext context,
    bool hasTarget,
    String targetName,
  ) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 4, 12, 8),
      child: Row(
        children: [
          Container(
            padding: const EdgeInsets.all(3),
            decoration: BoxDecoration(
              color: scheme.surfaceContainerLow,
              borderRadius: BorderRadius.circular(999),
              border: Border.all(
                color: scheme.outlineVariant
                    .withValues(alpha: isDark ? 0.4 : 0.6),
              ),
            ),
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                _FilterSegment(
                  label: '全部',
                  selected: _filter == 'all',
                  onTap: () => _onFilterChanged('all'),
                ),
                _FilterSegment(
                  label: '图片',
                  selected: _filter == 'image',
                  onTap: () => _onFilterChanged('image'),
                ),
                _FilterSegment(
                  label: '视频',
                  selected: _filter == 'video',
                  onTap: () => _onFilterChanged('video'),
                ),
              ],
            ),
          ),
          const SizedBox(width: 10),
          if (hasTarget)
            Expanded(
              child: Align(
                alignment: Alignment.centerRight,
                child: Container(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 10,
                    vertical: 5,
                  ),
                  decoration: BoxDecoration(
                    color: scheme.primaryContainer
                        .withValues(alpha: isDark ? 0.35 : 0.55),
                    borderRadius: BorderRadius.circular(999),
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        Icons.send_rounded,
                        size: 12,
                        color: scheme.primary,
                      ),
                      const SizedBox(width: 4),
                      Flexible(
                        child: Text(
                          '发送到 $targetName',
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: 11.5,
                            fontWeight: FontWeight.w600,
                            color: scheme.onPrimaryContainer,
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }

  Widget _buildPartialBanner(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 0, 12, 8),
      child: Material(
        color: AirClipTheme.offlineAmber
            .withValues(alpha: isDark ? 0.16 : 0.12),
        borderRadius: BorderRadius.circular(14),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: _requestPermission,
          borderRadius: BorderRadius.circular(14),
          child: Container(
            padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 9),
            decoration: BoxDecoration(
              borderRadius: BorderRadius.circular(14),
              border: Border.all(
                color: AirClipTheme.offlineAmber
                    .withValues(alpha: isDark ? 0.35 : 0.3),
              ),
            ),
            child: Row(
              children: [
                const Icon(
                  Icons.photo_library_outlined,
                  size: 16,
                  color: AirClipTheme.offlineAmber,
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    '当前仅可访问部分照片 · 点击管理权限',
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: 12.5,
                      fontWeight: FontWeight.w600,
                      color: scheme.onSurface,
                    ),
                  ),
                ),
                Icon(
                  Icons.chevron_right_rounded,
                  size: 18,
                  color: scheme.onSurfaceVariant,
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _buildGridContent(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;

    if (_loadingInitial && _items.isEmpty) {
      return const Center(child: CircularProgressIndicator());
    }

    if (_errorMessage != null && _items.isEmpty) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: FlCard(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                Icon(
                  Icons.error_outline_rounded,
                  size: 36,
                  color: scheme.error,
                ),
                const SizedBox(height: 12),
                Text(
                  _errorMessage!,
                  textAlign: TextAlign.center,
                  style: TextStyle(
                    fontSize: 14,
                    color: scheme.onSurface,
                  ),
                ),
                const SizedBox(height: 14),
                FilledButton.tonal(
                  onPressed: () =>
                      _reloadBucketsAndMedia(keepBucketIfPresent: true),
                  child: const Text('重试'),
                ),
              ],
            ),
          ),
        ),
      );
    }

    if (_items.isEmpty) {
      final emptyHint = switch (_filter) {
        'image' => '当前相册暂无图片',
        'video' => '当前相册暂无视频',
        _ => '当前相册暂无照片或视频',
      };
      return RefreshIndicator(
        onRefresh: () => _reloadBucketsAndMedia(keepBucketIfPresent: true),
        child: ListView(
          physics: const AlwaysScrollableScrollPhysics(),
          padding: const EdgeInsets.fromLTRB(24, 72, 24, 120),
          children: [
            Column(
              children: [
                Container(
                  width: 64,
                  height: 64,
                  decoration: BoxDecoration(
                    color: scheme.surfaceContainerHigh,
                    shape: BoxShape.circle,
                  ),
                  child: Icon(
                    Icons.photo_outlined,
                    size: 30,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
                const SizedBox(height: 14),
                Text(
                  emptyHint,
                  style: TextStyle(
                    fontSize: 15,
                    fontWeight: FontWeight.w600,
                    color: scheme.onSurface,
                  ),
                ),
                const SizedBox(height: 6),
                Text(
                  '可点击顶部相册名切换其他分类，或切换筛选条件',
                  textAlign: TextAlign.center,
                  style: TextStyle(
                    fontSize: 12.5,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
              ],
            ),
          ],
        ),
      );
    }

    return LayoutBuilder(
      builder: (context, constraints) {
        final crossAxisCount = constraints.maxWidth >= 600 ? 4 : 3;
        return RefreshIndicator(
          onRefresh: () => _reloadBucketsAndMedia(keepBucketIfPresent: true),
          child: CustomScrollView(
            controller: _scrollController,
            physics: const AlwaysScrollableScrollPhysics(),
            slivers: [
              SliverPadding(
                padding: const EdgeInsets.fromLTRB(10, 4, 10, 12),
                sliver: SliverGrid(
                  delegate: SliverChildBuilderDelegate(
                    (context, index) {
                      final item = _items[index];
                      final order = _selectionIndexFor(item.uri);
                      return _MediaGridTile(
                        key: ValueKey<String>(item.uri),
                        item: item,
                        selectionOrder: order,
                        cachedBytes: _peekThumb(item.id, item.kind),
                        loadThumb: () => _loadThumb(item.id, item.kind),
                        onTap: () => _toggleSelection(item),
                        onPreview: () => _showItemPreviewDialog(item),
                      );
                    },
                    childCount: _items.length,
                  ),
                  gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
                    crossAxisCount: crossAxisCount,
                    crossAxisSpacing: 6,
                    mainAxisSpacing: 6,
                    childAspectRatio: 1,
                  ),
                ),
              ),
              SliverToBoxAdapter(
                child: Padding(
                  padding: const EdgeInsets.fromLTRB(16, 6, 16, 112),
                  child: Center(
                    child: _loadingMore
                        ? const SizedBox(
                            width: 22,
                            height: 22,
                            child: CircularProgressIndicator(strokeWidth: 2.4),
                          )
                        : Text(
                            _hasMore
                                ? '继续下滑加载更多'
                                : '已显示全部 ${_items.length} 项',
                            style: TextStyle(
                              fontSize: 12,
                              color: scheme.onSurfaceVariant
                                  .withValues(alpha: 0.8),
                            ),
                          ),
                  ),
                ),
              ),
            ],
          ),
        );
      },
    );
  }

  Widget _buildPermissionPrompt(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final hasTarget =
        widget.targetName != null && widget.targetName!.trim().isNotEmpty;

    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(20),
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: FlCard(
            padding: const EdgeInsets.fromLTRB(22, 26, 22, 22),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                Container(
                  width: 68,
                  height: 68,
                  decoration: BoxDecoration(
                    color: scheme.primaryContainer,
                    borderRadius: BorderRadius.circular(22),
                  ),
                  child: Icon(
                    Icons.photo_library_rounded,
                    size: 34,
                    color: scheme.onPrimaryContainer,
                  ),
                ),
                const SizedBox(height: 18),
                Text(
                  '访问手机相册以按分类挑选图片与视频',
                  textAlign: TextAlign.center,
                  style: TextStyle(
                    fontSize: 17.5,
                    fontWeight: FontWeight.w700,
                    letterSpacing: -0.2,
                    color: scheme.onSurface,
                  ),
                ),
                const SizedBox(height: 8),
                Text(
                  hasTarget
                      ? '授权后可按相机、截图、微信及你自建的所有相册分类快速多选，直接流式原图发送到 ${widget.targetName!.trim()}。'
                      : '授权后可按相机、截图、微信及你自建的所有相册分类快速多选，直接流式原图发送。',
                  textAlign: TextAlign.center,
                  style: TextStyle(
                    fontSize: 13.5,
                    height: 1.5,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
                const SizedBox(height: 22),
                SizedBox(
                  width: double.infinity,
                  child: FilledButton.icon(
                    onPressed: _requestingPermission ? null : _requestPermission,
                    icon: _requestingPermission
                        ? SizedBox(
                            width: 16,
                            height: 16,
                            child: CircularProgressIndicator(
                              strokeWidth: 2,
                              color: scheme.onPrimary,
                            ),
                          )
                        : const Icon(Icons.lock_open_rounded, size: 18),
                    label: const Text('授权访问相册'),
                  ),
                ),
                const SizedBox(height: 10),
                SizedBox(
                  width: double.infinity,
                  child: OutlinedButton.icon(
                    onPressed: _openSystemPickerFallback,
                    icon: const Icon(Icons.folder_open_rounded, size: 18),
                    label: const Text('使用系统选择器（无需相册权限）'),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _buildBottomActionBar(
    BuildContext context,
    bool hasTarget,
    String targetName,
  ) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final count = _selectedByUri.length;
    final totalBytes = _selectedTotalBytes;

    return SafeArea(
      top: false,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(14, 0, 14, 12),
        child: Container(
          padding: const EdgeInsets.fromLTRB(16, 10, 10, 10),
          decoration: BoxDecoration(
            color: scheme.surfaceContainerHigh
                .withValues(alpha: isDark ? 0.96 : 0.98),
            borderRadius: BorderRadius.circular(24),
            border: Border.all(
              color: scheme.outlineVariant
                  .withValues(alpha: isDark ? 0.45 : 0.7),
            ),
            boxShadow: [
              BoxShadow(
                color: Colors.black.withValues(alpha: isDark ? 0.35 : 0.10),
                blurRadius: 20,
                offset: const Offset(0, 6),
              ),
            ],
          ),
          child: Row(
            children: [
              Expanded(
                child: count > 0
                    ? Column(
                        mainAxisSize: MainAxisSize.min,
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Row(
                            children: [
                              Flexible(
                                child: Text(
                                  '已选 $count 项 · ${formatBytes(totalBytes)}',
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: TextStyle(
                                    fontSize: 13.5,
                                    fontWeight: FontWeight.w700,
                                    color: scheme.onSurface,
                                  ),
                                ),
                              ),
                            ],
                          ),
                          const SizedBox(height: 2),
                          GestureDetector(
                            onTap: _clearSelections,
                            behavior: HitTestBehavior.opaque,
                            child: Padding(
                              padding: const EdgeInsets.symmetric(vertical: 2),
                              child: Row(
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  Icon(
                                    Icons.delete_sweep_outlined,
                                    size: 14,
                                    color: scheme.primary,
                                  ),
                                  const SizedBox(width: 4),
                                  Text(
                                    '清空已选',
                                    style: TextStyle(
                                      fontSize: 12,
                                      fontWeight: FontWeight.w600,
                                      color: scheme.primary,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ),
                        ],
                      )
                    : Text(
                        hasTarget
                            ? '选择要发送到 $targetName 的媒体'
                            : '点击图片或视频多选，长按可预览详情',
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontSize: 13,
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
              ),
              const SizedBox(width: 10),
              FilledButton(
                onPressed: count > 0 ? _confirmSend : null,
                style: FilledButton.styleFrom(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 20,
                    vertical: 12,
                  ),
                  shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(999),
                  ),
                ),
                child: Text(
                  count > 0 ? '发送 ($count)' : '发送',
                  style: const TextStyle(
                    fontSize: 14,
                    fontWeight: FontWeight.w700,
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _FilterSegment extends StatelessWidget {
  const _FilterSegment({
    required this.label,
    required this.selected,
    required this.onTap,
  });

  final String label;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Material(
      color: Colors.transparent,
      borderRadius: BorderRadius.circular(999),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onTap,
        borderRadius: BorderRadius.circular(999),
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 180),
          curve: Curves.easeOutCubic,
          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 6),
          decoration: BoxDecoration(
            color: selected ? scheme.primaryContainer : Colors.transparent,
            borderRadius: BorderRadius.circular(999),
          ),
          child: Text(
            label,
            style: TextStyle(
              fontSize: 13,
              fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
              color: selected
                  ? scheme.onPrimaryContainer
                  : scheme.onSurfaceVariant,
            ),
          ),
        ),
      ),
    );
  }
}

class _MediaGridTile extends StatefulWidget {
  const _MediaGridTile({
    super.key,
    required this.item,
    required this.selectionOrder,
    required this.cachedBytes,
    required this.loadThumb,
    required this.onTap,
    required this.onPreview,
  });

  final MediaItemInfo item;
  final int selectionOrder; // 0 if unselected, >= 1 if selected
  final Uint8List? cachedBytes;
  final Future<Uint8List?> Function() loadThumb;
  final VoidCallback onTap;
  final VoidCallback onPreview;

  @override
  State<_MediaGridTile> createState() => _MediaGridTileState();
}

class _MediaGridTileState extends State<_MediaGridTile> {
  Uint8List? _bytes;
  bool _requested = false;

  @override
  void initState() {
    super.initState();
    _bytes = widget.cachedBytes;
    if (_bytes == null) {
      _requestThumbnail();
    }
  }

  @override
  void didUpdateWidget(covariant _MediaGridTile oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.item.uri != widget.item.uri) {
      _bytes = widget.cachedBytes;
      _requested = false;
      if (_bytes == null) {
        _requestThumbnail();
      }
    } else if (_bytes == null && widget.cachedBytes != null) {
      _bytes = widget.cachedBytes;
    }
  }

  void _requestThumbnail() {
    if (_requested) return;
    _requested = true;
    final targetUri = widget.item.uri;
    unawaited(
      widget.loadThumb().then((data) {
        if (!mounted || widget.item.uri != targetUri) return;
        if (data != null && data.isNotEmpty) {
          setState(() => _bytes = data);
        }
      }),
    );
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isSelected = widget.selectionOrder > 0;
    final item = widget.item;

    return RepaintBoundary(
      child: GestureDetector(
        onTap: widget.onTap,
        onLongPress: widget.onPreview,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 160),
          curve: Curves.easeOutCubic,
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(13),
            border: Border.all(
              color: isSelected
                  ? scheme.primary
                  : scheme.outlineVariant.withValues(alpha: 0.25),
              width: isSelected ? 2.4 : 0.8,
            ),
            color: scheme.surfaceContainerHigh,
          ),
          child: ClipRRect(
            borderRadius: BorderRadius.circular(isSelected ? 10.5 : 12),
            child: Stack(
              fit: StackFit.expand,
              children: [
                AnimatedScale(
                  scale: isSelected ? 0.93 : 1.0,
                  duration: const Duration(milliseconds: 160),
                  curve: Curves.easeOutCubic,
                  child: ClipRRect(
                    borderRadius: BorderRadius.circular(isSelected ? 8 : 0),
                    child: _bytes != null
                        ? Image.memory(
                            _bytes!,
                            fit: BoxFit.cover,
                            gaplessPlayback: true,
                            filterQuality: FilterQuality.medium,
                          )
                        : ColoredBox(
                            color: scheme.surfaceContainerHigh,
                            child: Center(
                              child: Icon(
                                item.isVideo
                                    ? Icons.videocam_rounded
                                    : Icons.image_outlined,
                                size: 26,
                                color: scheme.onSurfaceVariant
                                    .withValues(alpha: 0.45),
                              ),
                            ),
                          ),
                  ),
                ),

                // Subtle dim overlay when selected for high-contrast badge readability
                if (isSelected)
                  IgnorePointer(
                    child: ColoredBox(
                      color: scheme.primary.withValues(alpha: 0.14),
                    ),
                  ),

                // Top-left subtle detail preview badge
                Positioned(
                  top: 6,
                  left: 6,
                  child: GestureDetector(
                    onTap: widget.onPreview,
                    behavior: HitTestBehavior.opaque,
                    child: Container(
                      width: 24,
                      height: 24,
                      decoration: BoxDecoration(
                        color: Colors.black.withValues(alpha: 0.42),
                        shape: BoxShape.circle,
                      ),
                      child: const Icon(
                        Icons.zoom_out_map_rounded,
                        size: 13,
                        color: Colors.white,
                      ),
                    ),
                  ),
                ),

                // Top-right selection sequence circle badge
                Positioned(
                  top: 6,
                  right: 6,
                  child: AnimatedContainer(
                    duration: const Duration(milliseconds: 160),
                    curve: Curves.easeOutCubic,
                    width: 24,
                    height: 24,
                    alignment: Alignment.center,
                    decoration: BoxDecoration(
                      color: isSelected
                          ? scheme.primary
                          : Colors.black.withValues(alpha: 0.28),
                      shape: BoxShape.circle,
                      border: Border.all(
                        color: isSelected ? scheme.onPrimary : Colors.white,
                        width: isSelected ? 1.5 : 1.6,
                      ),
                      boxShadow: [
                        BoxShadow(
                          color: Colors.black.withValues(alpha: 0.22),
                          blurRadius: 4,
                        ),
                      ],
                    ),
                    child: isSelected
                        ? Text(
                            '${widget.selectionOrder}',
                            style: TextStyle(
                              fontSize: widget.selectionOrder >= 100 ? 10 : 12,
                              fontWeight: FontWeight.w800,
                              color: scheme.onPrimary,
                              height: 1.0,
                            ),
                          )
                        : null,
                  ),
                ),

                // Bottom-left video duration & compact size capsule
                if (item.isVideo)
                  Positioned(
                    left: 6,
                    right: 6,
                    bottom: 6,
                    child: IgnorePointer(
                      child: Row(
                        children: [
                          Flexible(
                            child: Container(
                              padding: const EdgeInsets.symmetric(
                                horizontal: 6,
                                vertical: 3,
                              ),
                              decoration: BoxDecoration(
                                color: Colors.black.withValues(alpha: 0.62),
                                borderRadius: BorderRadius.circular(999),
                              ),
                              child: Row(
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  const Icon(
                                    Icons.play_arrow_rounded,
                                    size: 13,
                                    color: Colors.white,
                                  ),
                                  const SizedBox(width: 2),
                                  Flexible(
                                    child: Text(
                                      _formatVideoClock(item.durationMs),
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: const TextStyle(
                                        fontSize: 10.5,
                                        fontWeight: FontWeight.w700,
                                        color: Colors.white,
                                        height: 1.1,
                                      ),
                                    ),
                                  ),
                                  if (item.size > 0) ...[
                                    const SizedBox(width: 4),
                                    Flexible(
                                      child: Text(
                                        _formatCompactSize(item.size),
                                        maxLines: 1,
                                        overflow: TextOverflow.ellipsis,
                                        style: TextStyle(
                                          fontSize: 9.5,
                                          fontWeight: FontWeight.w500,
                                          color: Colors.white
                                              .withValues(alpha: 0.82),
                                          height: 1.1,
                                        ),
                                      ),
                                    ),
                                  ],
                                ],
                              ),
                            ),
                          ),
                        ],
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class _BucketPickerSheet extends StatefulWidget {
  const _BucketPickerSheet({
    required this.buckets,
    required this.selectedBucketId,
    required this.peekThumb,
    required this.loadThumb,
  });

  final List<MediaBucketInfo> buckets;
  final String selectedBucketId;
  final Uint8List? Function(int id, String kind) peekThumb;
  final Future<Uint8List?> Function(int id, String kind) loadThumb;

  @override
  State<_BucketPickerSheet> createState() => _BucketPickerSheetState();
}

class _BucketPickerSheetState extends State<_BucketPickerSheet> {
  final TextEditingController _searchCtrl = TextEditingController();
  String _query = '';

  @override
  void dispose() {
    _searchCtrl.dispose();
    super.dispose();
  }

  List<MediaBucketInfo> get _filteredBuckets {
    final q = _query.trim().toLowerCase();
    if (q.isEmpty) return widget.buckets;
    return widget.buckets
        .where((b) => b.name.toLowerCase().contains(q))
        .toList(growable: false);
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final filtered = _filteredBuckets;
    final maxHeight = MediaQuery.of(context).size.height * 0.78;
    final bottomInset = MediaQuery.of(context).viewInsets.bottom;

    return Padding(
      padding: EdgeInsets.only(bottom: bottomInset),
      child: Container(
        constraints: BoxConstraints(maxHeight: maxHeight),
        decoration: BoxDecoration(
          color: scheme.surfaceContainerLow,
          borderRadius: const BorderRadius.vertical(top: Radius.circular(28)),
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            const SizedBox(height: 10),
            Container(
              width: 38,
              height: 4,
              decoration: BoxDecoration(
                color: scheme.outlineVariant.withValues(alpha: 0.7),
                borderRadius: BorderRadius.circular(999),
              ),
            ),
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 14, 20, 10),
              child: Row(
                children: [
                  Text(
                    '选择相册',
                    style: TextStyle(
                      fontSize: 18,
                      fontWeight: FontWeight.w700,
                      letterSpacing: -0.2,
                      color: scheme.onSurface,
                    ),
                  ),
                  const SizedBox(width: 8),
                  Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 8,
                      vertical: 2,
                    ),
                    decoration: BoxDecoration(
                      color: scheme.surfaceContainerHigh,
                      borderRadius: BorderRadius.circular(999),
                    ),
                    child: Text(
                      '${widget.buckets.length} 个相册',
                      style: TextStyle(
                        fontSize: 11.5,
                        fontWeight: FontWeight.w600,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                  ),
                  const Spacer(),
                  IconButton(
                    visualDensity: VisualDensity.compact,
                    icon: const Icon(Icons.close_rounded, size: 20),
                    onPressed: () => Navigator.of(context).pop(),
                  ),
                ],
              ),
            ),
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
              child: TextField(
                controller: _searchCtrl,
                onChanged: (v) => setState(() => _query = v),
                textInputAction: TextInputAction.search,
                decoration: InputDecoration(
                  isDense: true,
                  hintText: '搜索相册（如：相机、截图、证件、素材）',
                  prefixIcon: const Icon(Icons.search_rounded, size: 20),
                  suffixIcon: _query.isNotEmpty
                      ? IconButton(
                          icon: const Icon(Icons.clear_rounded, size: 18),
                          onPressed: () {
                            _searchCtrl.clear();
                            setState(() => _query = '');
                          },
                        )
                      : null,
                ),
              ),
            ),
            Flexible(
              child: filtered.isEmpty
                  ? Padding(
                      padding: const EdgeInsets.fromLTRB(24, 28, 24, 42),
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Icon(
                            Icons.search_off_rounded,
                            size: 36,
                            color: scheme.onSurfaceVariant
                                .withValues(alpha: 0.6),
                          ),
                          const SizedBox(height: 10),
                          Text(
                            '未找到匹配「${_query.trim()}」的相册',
                            style: TextStyle(
                              fontSize: 14,
                              color: scheme.onSurfaceVariant,
                            ),
                          ),
                        ],
                      ),
                    )
                  : ListView.separated(
                      shrinkWrap: true,
                      padding: const EdgeInsets.fromLTRB(12, 0, 12, 20),
                      itemCount: filtered.length,
                      separatorBuilder: (_, _) => const SizedBox(height: 4),
                      itemBuilder: (context, index) {
                        final bucket = filtered[index];
                        final selected = bucket.id == widget.selectedBucketId;
                        return _BucketListRow(
                          key: ValueKey<String>(bucket.id),
                          bucket: bucket,
                          selected: selected,
                          cachedBytes: widget.peekThumb(
                            bucket.coverId,
                            bucket.coverKind,
                          ),
                          loadThumb: () => widget.loadThumb(
                            bucket.coverId,
                            bucket.coverKind,
                          ),
                          onTap: () => Navigator.of(context).pop(bucket.id),
                        );
                      },
                    ),
            ),
          ],
        ),
      ),
    );
  }
}

class _BucketListRow extends StatefulWidget {
  const _BucketListRow({
    super.key,
    required this.bucket,
    required this.selected,
    required this.cachedBytes,
    required this.loadThumb,
    required this.onTap,
  });

  final MediaBucketInfo bucket;
  final bool selected;
  final Uint8List? cachedBytes;
  final Future<Uint8List?> Function() loadThumb;
  final VoidCallback onTap;

  @override
  State<_BucketListRow> createState() => _BucketListRowState();
}

class _BucketListRowState extends State<_BucketListRow> {
  Uint8List? _bytes;

  @override
  void initState() {
    super.initState();
    _bytes = widget.cachedBytes;
    if (_bytes == null && widget.bucket.coverId > 0) {
      final coverId = widget.bucket.coverId;
      unawaited(
        widget.loadThumb().then((data) {
          if (!mounted || widget.bucket.coverId != coverId) return;
          if (data != null && data.isNotEmpty) {
            setState(() => _bytes = data);
          }
        }),
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final bucket = widget.bucket;

    return Material(
      color: widget.selected
          ? scheme.primaryContainer.withValues(alpha: isDark ? 0.35 : 0.5)
          : Colors.transparent,
      borderRadius: BorderRadius.circular(16),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: widget.onTap,
        borderRadius: BorderRadius.circular(16),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
          child: Row(
            children: [
              ClipRRect(
                borderRadius: BorderRadius.circular(12),
                child: SizedBox(
                  width: 48,
                  height: 48,
                  child: _bytes != null
                      ? Image.memory(
                          _bytes!,
                          fit: BoxFit.cover,
                          gaplessPlayback: true,
                        )
                      : ColoredBox(
                          color: scheme.surfaceContainerHigh,
                          child: Icon(
                            bucket.coverKind == 'video'
                                ? Icons.videocam_rounded
                                : Icons.photo_library_outlined,
                            size: 22,
                            color: scheme.onSurfaceVariant
                                .withValues(alpha: 0.6),
                          ),
                        ),
                ),
              ),
              const SizedBox(width: 13),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      bucket.name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: 15,
                        fontWeight:
                            widget.selected ? FontWeight.w700 : FontWeight.w600,
                        color: scheme.onSurface,
                      ),
                    ),
                    const SizedBox(height: 2),
                    Text(
                      '${bucket.count} 项',
                      style: TextStyle(
                        fontSize: 12.5,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                  ],
                ),
              ),
              if (widget.selected)
                Icon(
                  Icons.check_circle_rounded,
                  size: 22,
                  color: scheme.primary,
                ),
            ],
          ),
        ),
      ),
    );
  }
}

class _MediaPreviewDialog extends StatefulWidget {
  const _MediaPreviewDialog({
    required this.item,
    required this.initialBytes,
    required this.isSelected,
    required this.loadHighRes,
  });

  final MediaItemInfo item;
  final Uint8List? initialBytes;
  final bool isSelected;
  final Future<Uint8List?> Function() loadHighRes;

  @override
  State<_MediaPreviewDialog> createState() => _MediaPreviewDialogState();
}

class _MediaPreviewDialogState extends State<_MediaPreviewDialog> {
  Uint8List? _bytes;

  @override
  void initState() {
    super.initState();
    _bytes = widget.initialBytes;
    unawaited(
      widget.loadHighRes().then((data) {
        if (!mounted || data == null || data.isEmpty) return;
        setState(() => _bytes = data);
      }),
    );
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final item = widget.item;

    return Dialog(
      insetPadding: const EdgeInsets.symmetric(horizontal: 20, vertical: 24),
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 420),
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              ClipRRect(
                borderRadius: BorderRadius.circular(18),
                child: AspectRatio(
                  aspectRatio: 4 / 3,
                  child: Stack(
                    fit: StackFit.expand,
                    children: [
                      ColoredBox(
                        color: scheme.surfaceContainerHighest,
                        child: _bytes != null
                            ? Image.memory(
                                _bytes!,
                                fit: BoxFit.contain,
                                gaplessPlayback: true,
                              )
                            : Center(
                                child: Icon(
                                  item.isVideo
                                      ? Icons.videocam_rounded
                                      : Icons.image_outlined,
                                  size: 42,
                                  color: scheme.onSurfaceVariant,
                                ),
                              ),
                      ),
                      if (item.isVideo)
                        Positioned(
                          left: 10,
                          bottom: 10,
                          child: Container(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 9,
                              vertical: 4,
                            ),
                            decoration: BoxDecoration(
                              color: Colors.black.withValues(alpha: 0.66),
                              borderRadius: BorderRadius.circular(999),
                            ),
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                const Icon(
                                  Icons.play_arrow_rounded,
                                  size: 15,
                                  color: Colors.white,
                                ),
                                const SizedBox(width: 3),
                                Text(
                                  _formatVideoClock(item.durationMs),
                                  style: const TextStyle(
                                    fontSize: 12,
                                    fontWeight: FontWeight.w700,
                                    color: Colors.white,
                                  ),
                                ),
                              ],
                            ),
                          ),
                        ),
                    ],
                  ),
                ),
              ),
              const SizedBox(height: 14),
              Text(
                item.displayName.isNotEmpty ? item.displayName : '未命名媒体',
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: 15.5,
                  fontWeight: FontWeight.w700,
                  color: scheme.onSurface,
                ),
              ),
              const SizedBox(height: 10),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: [
                  _DetailChip(
                    icon: Icons.photo_album_outlined,
                    label: item.bucketName.isNotEmpty ? item.bucketName : '根目录',
                  ),
                  _DetailChip(
                    icon: Icons.data_usage_rounded,
                    label: formatBytes(item.size),
                  ),
                  _DetailChip(
                    icon: item.isVideo
                        ? Icons.videocam_outlined
                        : Icons.image_outlined,
                    label: item.isVideo ? '视频' : '图片',
                  ),
                ],
              ),
              const SizedBox(height: 16),
              Row(
                mainAxisAlignment: MainAxisAlignment.end,
                children: [
                  TextButton(
                    onPressed: () => Navigator.of(context).pop(false),
                    child: const Text('关闭'),
                  ),
                  const SizedBox(width: 8),
                  FilledButton.icon(
                    onPressed: () => Navigator.of(context).pop(true),
                    icon: Icon(
                      widget.isSelected
                          ? Icons.remove_circle_outline_rounded
                          : Icons.check_circle_outline_rounded,
                      size: 18,
                    ),
                    label: Text(widget.isSelected ? '取消选中' : '加入已选'),
                  ),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _DetailChip extends StatelessWidget {
  const _DetailChip({
    required this.icon,
    required this.label,
  });

  final IconData icon;
  final String label;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
      decoration: BoxDecoration(
        color: scheme.surfaceContainerHighest.withValues(alpha: 0.6),
        borderRadius: BorderRadius.circular(999),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(icon, size: 13.5, color: scheme.onSurfaceVariant),
          const SizedBox(width: 5),
          Text(
            label,
            style: TextStyle(
              fontSize: 12,
              fontWeight: FontWeight.w600,
              color: scheme.onSurface,
            ),
          ),
        ],
      ),
    );
  }
}

String _formatVideoClock(int durationMs) {
  final totalSeconds = (durationMs / 1000).round().clamp(0, 359999);
  final hours = totalSeconds ~/ 3600;
  final minutes = (totalSeconds % 3600) ~/ 60;
  final seconds = totalSeconds % 60;
  final secStr = seconds.toString().padLeft(2, '0');
  if (hours > 0) {
    final minStr = minutes.toString().padLeft(2, '0');
    return '$hours:$minStr:$secStr';
  }
  return '$minutes:$secStr';
}

String _formatCompactSize(int bytes) {
  if (bytes < 1024 * 1024) {
    final kb = (bytes / 1024.0).round().clamp(1, 999);
    return '${kb}K';
  }
  final mb = bytes / (1024.0 * 1024.0);
  if (mb < 1024.0) {
    return mb >= 100 ? '${mb.toStringAsFixed(0)}M' : '${mb.toStringAsFixed(1)}M';
  }
  return '${(mb / 1024.0).toStringAsFixed(1)}G';
}
