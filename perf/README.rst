Performance measurement scripts
===================================

Scripts to compare the performance of kitty with that of other terminals. They
measure all the installed terminals from a fixed set. Run them from the root of
the kitty source tree, after building kitty, with ``--help`` to see the
available options.

``perf/throughput.py``
    Runs ``kitten __benchmark__`` in every terminal to measure how fast it
    processes various types of data. Linux only.

``perf/latency.py``
    Measures the time from a key press to its effect being shown on the screen.
    Works on macOS and on Linux with sway.

See `performance.rst <../docs/performance.rst>`__ for details and results.
