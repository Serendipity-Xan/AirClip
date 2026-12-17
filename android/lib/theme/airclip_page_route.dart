import 'package:flutter/cupertino.dart' show CupertinoPageTransition;
import 'package:flutter/material.dart';

/// Keeps the whole viewport opaque while the new page's contents move in.
class AirClipPageRoute<T> extends MaterialPageRoute<T> {
  AirClipPageRoute({required super.builder, this.backgroundColor})
    : _settingsTransition = false;

  AirClipPageRoute.settings({required super.builder, this.backgroundColor})
    : _settingsTransition = true;

  final Color? backgroundColor;
  final bool _settingsTransition;

  @override
  Duration get transitionDuration =>
      Duration(milliseconds: _settingsTransition ? 380 : 260);

  @override
  Duration get reverseTransitionDuration =>
      Duration(milliseconds: _settingsTransition ? 300 : 220);

  // Leave the covered route still. Navigator keeps its state for back navigation
  // and takes it offstage when this opaque route finishes entering.
  @override
  bool canTransitionFrom(TransitionRoute<dynamic> previousRoute) => false;

  @override
  Widget buildTransitions(
    BuildContext context,
    Animation<double> animation,
    Animation<double> secondaryAnimation,
    Widget child,
  ) {
    final theme = Theme.of(context);
    final builder = theme.pageTransitionsTheme.builders[theme.platform];
    if (builder is! CupertinoPageTransitionsBuilder) {
      return super.buildTransitions(
        context,
        animation,
        secondaryAnimation,
        child,
      );
    }

    // Keep Flutter's edge gesture detector, without its full-width push or
    // leading shadow. Only a pop should uncover the page underneath.
    final transition = builder.buildTransitions(
      this,
      context,
      animation,
      secondaryAnimation,
      child,
    );
    if (transition is! CupertinoPageTransition) return transition;
    final dragging = transition.linearTransition;
    final surface = backgroundColor ?? theme.scaffoldBackgroundColor;
    // Let settings content become readable while the slide is still settling.
    final slideCurve = _settingsTransition
        ? const Cubic(0.32, 0.12, 0.38, 1)
        : Curves.easeOutCubic;
    final progress = dragging
        ? animation
        : animation.drive(CurveTween(curve: slideCurve));
    final opacity = _settingsTransition && !dragging
        ? animation.drive(CurveTween(curve: Curves.easeOutQuad))
        : progress;
    return ClipRect(
      child: AnimatedBuilder(
        animation: progress,
        builder: (context, child) {
          final popping = animation.status == AnimationStatus.reverse;
          return ColoredBox(
            color: dragging
                ? Colors.transparent
                : popping
                ? surface.withValues(alpha: progress.value)
                : surface,
            child: child,
          );
        },
        child: SizedBox.expand(
          child: SlideTransition(
            textDirection: Directionality.of(context),
            position: progress.drive(
              Tween(begin: Offset(dragging ? 1 : 0.08, 0), end: Offset.zero),
            ),
            child: FadeTransition(
              opacity: dragging ? kAlwaysCompleteAnimation : opacity,
              child: transition.child,
            ),
          ),
        ),
      ),
    );
  }
}
