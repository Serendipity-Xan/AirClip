import 'package:flutter/material.dart';

import '../models/airclip_models.dart';
import '../theme/airclip_theme.dart';

/// Compact frosted-glass floating progress card rendered above [FlCapsuleNavBar]
/// during active, completed, or failed file transfers.
class TransferProgressBanner extends StatelessWidget {
  const TransferProgressBanner({
    super.key,
    required this.progress,
  });

  final TransferProgress? progress;

  @override
  Widget build(BuildContext context) {
    final p = progress;
    final visible = p != null && (p.active || p.completed || p.error != null);

    return AnimatedSwitcher(
      duration: const Duration(milliseconds: 260),
      reverseDuration: const Duration(milliseconds: 210),
      switchInCurve: Curves.easeOutCubic,
      switchOutCurve: Curves.easeInCubic,
      transitionBuilder: (child, animation) {
        final slide = Tween<Offset>(
          begin: const Offset(0, 0.22),
          end: Offset.zero,
        ).animate(animation);
        return FadeTransition(
          opacity: animation,
          child: SlideTransition(
            position: slide,
            child: SizeTransition(
              sizeFactor: animation,
              axisAlignment: -1.0,
              child: child,
            ),
          ),
        );
      },
      child: visible
          ? _TransferBannerCard(
              key: const ValueKey('transfer_progress_banner_card'),
              progress: p,
            )
          : const SizedBox.shrink(
              key: ValueKey('transfer_progress_banner_empty'),
            ),
    );
  }
}

class _TransferBannerCard extends StatelessWidget {
  const _TransferBannerCard({
    super.key,
    required this.progress,
  });

  final TransferProgress progress;

  String? _routeLabel(String route) => switch (route) {
        'usb' => 'USB 有线',
        'lan' => '局域网',
        'p2p' => 'P2P',
        'stream' => '公网流式',
        'offline' => '离线暂存',
        _ => null,
      };

  String _formatEta(int remainingBytes, int speedBps) {
    if (remainingBytes <= 0 || speedBps <= 0) return '';
    final sec = (remainingBytes / speedBps).ceil();
    if (sec < 60) return '剩 ${sec}s';
    if (sec < 3600) {
      final m = sec ~/ 60;
      final s = sec % 60;
      return s > 0 ? '剩 ${m}m${s}s' : '剩 ${m}m';
    }
    final h = sec ~/ 3600;
    final m = (sec % 3600) ~/ 60;
    return m > 0 ? '剩 ${h}h${m}m' : '剩 ${h}h';
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final p = progress;

    final bool hasError = p.error != null;
    final Color accent;
    final IconData statusIcon;

    if (hasError) {
      accent = AirClipTheme.errorRed;
      statusIcon = Icons.error_outline_rounded;
    } else if (p.completed) {
      accent = AirClipTheme.lanGreen;
      statusIcon = Icons.check_circle_rounded;
    } else if (p.isSending) {
      accent = scheme.primary;
      statusIcon = Icons.upload_rounded;
    } else {
      accent = p.route == 'p2p' ? AirClipTheme.p2pTeal : AirClipTheme.lanGreen;
      statusIcon = Icons.download_rounded;
    }

    final surfaceBg = isDark
        ? Color.alphaBlend(
            accent.withValues(alpha: 0.08),
            scheme.surfaceContainerHigh,
          ).withValues(alpha: 0.96)
        : Color.alphaBlend(
            accent.withValues(alpha: 0.05),
            scheme.surfaceContainerLowest,
          ).withValues(alpha: 0.97);

    final borderColor = accent.withValues(alpha: isDark ? 0.36 : 0.28);
    final routeLabel = _routeLabel(p.route);
    final fraction = p.fraction;

    final String titleText;
    if (p.completed) {
      titleText = p.filename.isNotEmpty ? p.filename : '传输完成';
    } else if (p.filename.isNotEmpty) {
      titleText = p.filename;
    } else {
      titleText = p.isSending ? '正在发送文件...' : '正在接收文件...';
    }

    final String trailingText;
    if (hasError) {
      trailingText = '失败';
    } else if (p.completed) {
      trailingText = p.filename.isNotEmpty ? '传输完成' : '100%';
    } else if (fraction != null) {
      trailingText = '${(fraction * 100).round()}%';
    } else {
      trailingText = p.isSending ? '发送中' : '接收中';
    }

    final double? barValue = p.completed
        ? 1.0
        : (hasError ? (fraction ?? 1.0) : fraction);

    final String leftMetric;
    if (p.hasKnownTotal) {
      final done = p.completed ? p.bytesTotal : p.bytesDone;
      leftMetric = '${formatBytes(done)} / ${formatBytes(p.bytesTotal)}';
    } else if (p.bytesDone > 0) {
      leftMetric = '已传 ${formatBytes(p.bytesDone)}';
    } else {
      leftMetric = p.isSending ? '准备发送...' : '准备接收...';
    }

    final String rightMetric;
    if (p.completed) {
      if (p.peerName.isNotEmpty) {
        rightMetric = p.isSending ? '已发往 ${p.peerName}' : '来自 ${p.peerName}';
      } else {
        rightMetric = '已完成';
      }
    } else {
      final speed = formatSpeedBps(p.speedBps);
      final eta = (p.hasKnownTotal && p.speedBps > 0)
          ? _formatEta(p.bytesTotal - p.bytesDone, p.speedBps)
          : '';
      if (speed.isNotEmpty && eta.isNotEmpty) {
        rightMetric = '$speed · $eta';
      } else if (speed.isNotEmpty) {
        rightMetric = speed;
      } else if (p.peerName.isNotEmpty) {
        rightMetric = p.peerName;
      } else {
        rightMetric = '';
      }
    }

    return RepaintBoundary(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
        child: Container(
          padding: const EdgeInsets.fromLTRB(13, 11, 13, 11),
          decoration: BoxDecoration(
            color: surfaceBg,
            borderRadius: BorderRadius.circular(20),
            border: Border.all(color: borderColor, width: 1),
            boxShadow: [
              BoxShadow(
                color: Colors.black.withValues(alpha: isDark ? 0.34 : 0.08),
                blurRadius: 16,
                offset: const Offset(0, 5),
                spreadRadius: -2,
              ),
            ],
          ),
          child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  // Row 1: status icon + filename + file index + route chip + percentage
                  Row(
                    children: [
                      Container(
                        width: 28,
                        height: 28,
                        decoration: BoxDecoration(
                          color: accent.withValues(alpha: isDark ? 0.22 : 0.13),
                          borderRadius: BorderRadius.circular(9),
                        ),
                        child: Icon(statusIcon, size: 16, color: accent),
                      ),
                      const SizedBox(width: 9),
                      Expanded(
                        child: Text(
                          titleText,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: 13.5,
                            fontWeight: FontWeight.w700,
                            color: scheme.onSurface,
                          ),
                        ),
                      ),
                      if (p.fileTotal > 1) ...[
                        const SizedBox(width: 6),
                        Container(
                          padding: const EdgeInsets.symmetric(
                            horizontal: 6,
                            vertical: 2,
                          ),
                          decoration: BoxDecoration(
                            color: scheme.surfaceContainerHighest
                                .withValues(alpha: isDark ? 0.7 : 0.85),
                            borderRadius: BorderRadius.circular(999),
                          ),
                          child: Text(
                            '${p.fileIndex.clamp(1, p.fileTotal)}/${p.fileTotal}',
                            style: TextStyle(
                              fontSize: 10.5,
                              fontWeight: FontWeight.w600,
                              color: scheme.onSurfaceVariant,
                              fontFeatures: const [
                                FontFeature.tabularFigures(),
                              ],
                            ),
                          ),
                        ),
                      ],
                      if (routeLabel != null) ...[
                        const SizedBox(width: 5),
                        Container(
                          padding: const EdgeInsets.symmetric(
                            horizontal: 7,
                            vertical: 2,
                          ),
                          decoration: BoxDecoration(
                            color:
                                accent.withValues(alpha: isDark ? 0.20 : 0.11),
                            borderRadius: BorderRadius.circular(999),
                          ),
                          child: Text(
                            routeLabel,
                            style: TextStyle(
                              fontSize: 10.5,
                              fontWeight: FontWeight.w600,
                              color: accent,
                            ),
                          ),
                        ),
                      ],
                      const SizedBox(width: 7),
                      Text(
                        trailingText,
                        style: TextStyle(
                          fontSize: 13,
                          fontWeight: FontWeight.w800,
                          color: accent,
                          fontFeatures: const [FontFeature.tabularFigures()],
                        ),
                      ),
                    ],
                  ),
                  const SizedBox(height: 9),

                  // Row 2: sleek rounded progress indicator
                  ClipRRect(
                    borderRadius: BorderRadius.circular(999),
                    child: LinearProgressIndicator(
                      value: barValue,
                      minHeight: 5,
                      color: accent,
                      backgroundColor:
                          accent.withValues(alpha: isDark ? 0.18 : 0.12),
                    ),
                  ),
                  const SizedBox(height: 7),

                  // Row 3: error or bytes + live speed / ETA
                  if (hasError)
                    Text(
                      p.error!,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: const TextStyle(
                        fontSize: 11.5,
                        fontWeight: FontWeight.w500,
                        color: AirClipTheme.errorRed,
                      ),
                    )
                  else
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            leftMetric,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: 11.5,
                              fontWeight: FontWeight.w500,
                              color: scheme.onSurfaceVariant,
                              fontFeatures: const [
                                FontFeature.tabularFigures(),
                              ],
                            ),
                          ),
                        ),
                        if (rightMetric.isNotEmpty) ...[
                          const SizedBox(width: 8),
                          Text(
                            rightMetric,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              fontSize: 11.5,
                              fontWeight: FontWeight.w600,
                              color: p.completed
                                  ? AirClipTheme.lanGreen
                                  : scheme.onSurface.withValues(alpha: 0.78),
                              fontFeatures: const [
                                FontFeature.tabularFigures(),
                              ],
                            ),
                          ),
                        ],
                      ],
                    ),
                ],
              ),
        ),
      ),
    );
  }
}
