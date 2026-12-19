import 'package:flutter/material.dart';

/// The drag can only expose the action. Only a separate button tap commits it.
class HistorySwipe extends StatefulWidget {
  const HistorySwipe({
    super.key,
    required this.child,
    required this.onRemove,
    this.all = false,
  });

  final Widget child;
  final VoidCallback onRemove;
  final bool all;

  @override
  State<HistorySwipe> createState() => _HistorySwipeState();
}

class _HistorySwipeState extends State<HistorySwipe>
    with SingleTickerProviderStateMixin {
  late final _slide = AnimationController(
    vsync: this,
    duration: const Duration(milliseconds: 160),
  );

  @override
  void dispose() {
    _slide.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final width = widget.all ? 100.0 : 84.0;
    final colors = Theme.of(context).colorScheme;
    final label = widget.all ? '全部移除' : '移除';
    return GestureDetector(
      behavior: HitTestBehavior.opaque,
      onHorizontalDragStart: (_) => _slide.stop(),
      onHorizontalDragUpdate: (d) => _slide.value -= d.delta.dx / width,
      onHorizontalDragCancel: () => _slide.reverse(),
      onHorizontalDragEnd: (d) {
        final velocity = d.velocity.pixelsPerSecond.dx;
        if (velocity < -300 || (velocity < 300 && _slide.value >= .45)) {
          _slide.forward();
        } else {
          _slide.reverse();
        }
      },
      child: ClipRect(
        child: AnimatedBuilder(
          animation: _slide,
          child: widget.child,
          builder: (context, child) => Stack(
            fit: StackFit.passthrough,
            children: [
              if (_slide.value > 0)
                Positioned(
                  top: 0,
                  bottom: 0,
                  right: 0,
                  width: width - 8,
                  child: Material(
                    borderRadius: BorderRadius.circular(20),
                    color: colors.errorContainer,
                    child: InkWell(
                      borderRadius: BorderRadius.circular(20),
                      onTap: !_slide.isCompleted ? null : () {
                        _slide.reverse();
                        widget.onRemove();
                      },
                      child: Center(
                        child: FittedBox(
                          fit: BoxFit.scaleDown,
                          child: Column(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Icon(Icons.remove_circle_outline_rounded,
                                  color: colors.onErrorContainer),
                              const SizedBox(height: 4),
                              Text(label, style: TextStyle(
                                color: colors.onErrorContainer,
                                fontWeight: FontWeight.w600,
                              )),
                            ],
                          ),
                        ),
                      ),
                    ),
                  ),
                ),
              Transform.translate(
                offset: Offset(-width * _slide.value, 0),
                child: GestureDetector(
                  behavior: HitTestBehavior.opaque,
                  onTap: _slide.value > 0 ? () => _slide.reverse() : null,
                  child: IgnorePointer(ignoring: _slide.value > 0, child: child),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
