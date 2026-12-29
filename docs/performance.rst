Performance
===================

The main goals for |kitty| performance are user perceived latency while typing
and "smoothness" while scrolling as well as CPU usage. |kitty| tries hard to
find an optimum balance for these. To that end it keeps a cache of each
rendered glyph in video RAM so that font rendering is not a bottleneck.
Interaction with child programs takes place in a separate thread from
rendering, to improve smoothness. Parsing of the byte stream is done using
`vector CPU instructions
<https://en.wikipedia.org/wiki/Single_instruction,_multiple_data>`__ for
maximum performance. Updates to the screen typically require sending just a few
bytes to the GPU.

Output from programs is parsed as soon as it is received. kitty redraws the
screen only when something changes and the pacing of redraws is controlled by
the :opt:`render_interval` option. By default, redraws are synced to the
refresh rate of the monitor, using the render frames provided by the windowing
system: the Wayland frame callbacks, the macOS display link, or on X11, the
vertical blank notifications of the Present extension. This means kitty never
draws frames that cannot be displayed, does not cause `screen tearing
<https://en.wikipedia.org/wiki/Screen_tearing>`__, and stops drawing when its
window is hidden. The first redraw after the screen has been idle happens
immediately, so syncing to the monitor does not add latency to typing.

You can also ask kitty to redraw on a schedule instead, using a fixed minimum
interval between frames, or cap the frame rate while still syncing to the
monitor, for example, to save energy on high refresh rate monitors. See
:ref:`conf-kitty-performance` for details.

Benchmarks
-------------

Measuring terminal emulator performance is fairly subtle, there are three main
axes on which performance is measured: Energy usage for typical tasks,
Keyboard to screen latency, and throughput (processing large amounts of data).

Keyboard to screen latency
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

This is the time from pressing a key to its effect being shown on the screen.
kitty has best in class keyboard to screen latency, both when idle and while
programs are producing output.

It can be measured with the :repo_file:`latency.py` script in the kitty source
code, which runs in all installed terminals from a fixed set, on macOS and on
Linux. It sends key presses to the terminal and captures the screen to find when
their effect is shown, without needing any changes to the terminals.

macOS
""""""""

On macOS, key presses are sent via the window server, so the script measures
everything except for the delays in the keyboard and the monitor. The
measurements below were taken on an Apple M5 running macOS 27.0, with
the built-in 60 Hz display and a window size of 80x25 cells. The numbers are
milliseconds, the median followed by the 95th percentile, lower is better. Each is
from 400 key presses in eight separate runs.

.. _latency_table:

=================  =======  =======  =======
Terminal           Idle     Redraw   Flood
=================  =======  =======  =======
kitty 1.0.0        28 / 35  39 / 48  38 / 45
alacritty 0.17.0   29 / 36  41 / 49  38 / 48
Terminal.app 2.15  45 / 52  49 / 65  49 / 63
iTerm2 3.7.9       42 / 54  49 / 65  55 / 81
ghostty 1.4.0      45 / 53  60 / 66  58 / 66
wezterm 20240203   59 / 67  49 / 66  72 / 86
=================  =======  =======  =======

In the Idle column, the program running in the terminal only responds to key
presses. In the Redraw column, it also redraws the full screen sixty times
a second and in the Flood column, it does so as fast as it can.

.. note::

   A refresh of a 60 Hz monitor takes 16.7 ms and keys are pressed at random
   times during it, so a part of the latency is just waiting for the monitor.
   kitty, alacritty, ghostty and wezterm were run with their default settings,
   except for the font and window size. Terminal.app and iTerm2 were run with
   the settings of the user, as they cannot be told to ignore them.

Linux
""""""""

On Linux, every run happens in a new headless `sway <https://swaywm.org/>`__.
There is no physical monitor, so the numbers do not include any monitor time,
which shows the latency added by the terminal (together with the compositor)
even more clearly. The measurements below were taken with sway 1.12 running
Linux 7.3 on an ``AMD Ryzen AI 7 PRO 360``, with everything pinned to its fast
cores, a headless output refreshing at 60 Hz, Noto Sans Mono 11pt and a window
size of 80x25 cells. As for macOS, the numbers are milliseconds, the median
followed by the 95th percentile, from 400 key presses in eight separate runs,
and lower is better. All terminals were run with their default settings, except
for the font and window size.

.. _latency_table_linux:

=================  =======  =======  =======
Terminal           Idle     Redraw   Flood
=================  =======  =======  =======
kitty 1.0.0        2 / 3    23 / 32  24 / 31
foot 1.29.0        3 / 3    23 / 32  19 / 28
alacritty 0.17.0   2 / 3    23 / 32  24 / 31
ghostty 1.4.0      19 / 27  22 / 31  24 / 32
wezterm 20260716   18 / 19  25 / 33  46 / 62
=================  =======  =======  =======

The Idle column shows the difference between terminals most directly. kitty,
alacritty and foot show the effect of a key press within a few milliseconds,
while ghostty and wezterm take longer than the 16.7 ms between two refreshes of
the output. When the program is also producing output, redraws are still paced by
the refresh rate of the headless output, so these numbers include some waiting
for the next refresh. These numbers should not be compared with the macOS ones,
as the hardware, the display system and the method of measurement all differ.

Tuning for latency
""""""""""""""""""""

Note that to minimize latency at the expense of more energy usage, use the
following settings in kitty.conf::

    render_interval 2
    wayland_enable_ime no

This makes kitty redraw as soon as possible after something changes, rather
than waiting for the next refresh of the monitor, while drawing at most 500
frames a second. On X11 without a compositor, this can cause screen tearing.
On Wayland, the compositor will still only show one frame per refresh of the
monitor, so the gains are small.

To reduce energy usage instead, you can limit the frame rate, while still
syncing to the monitor, for example, to about 30 frames a second, with::

    render_interval monitor 33

There are also older, third party measurements. `Hardware based measurements on
macOS <https://thume.ca/2020/05/20/making-a-latency-tester/>`__ from 2020 show
that kitty and Apple's Terminal.app share the crown for best latency. These were
done with the now removed ``input_delay`` option at its default value of ``3 ms``.

`Typometer <https://pavelfatin.com/typometer/>`__ `based measurements on Linux
<https://github.com/kovidgoyal/kitty/issues/2701#issuecomment-911089374>`__
show that kitty has far and away the best latency of the terminals tested.

.. _throughput:

Throughput
^^^^^^^^^^^^^^^^

kitty has a builtin kitten to measure throughput, it works by dumping large
amounts of data of different types into the tty device and measuring how fast
the terminal parses and responds to it. To run the tests yourself, run
``kitten __benchmark__`` in the terminal emulator you want to test, where the
kitten binary is part of the kitty install. To compare multiple terminals, use
the :repo_file:`comparative_benchmark.py` script in the kitty source code, which
runs the benchmark in all installed terminals from the set below, on a
Linux+Wayland system.

The measurements below were taken with the same font (DejaVu Sans Mono 11pt),
window size (120x40 cells) and otherwise default settings for all terminals,
on the same computer, running Linux 7.3 under Wayland with an ``AMD
Ryzen AI 7 PRO 360``, with the terminals pinned to its fast cores. The numbers
are megabytes per second of data that the terminal processes, higher is better,
and are the median of several runs.
Entries are in order of decreasing average performance.

.. _throughput_table:

===========================  =====  =======  =====  ======  ======  =======
Terminal                     ASCII  Unicode  CSI    Colors  Images  Average
===========================  =====  =======  =====  ======  ======  =======
kitty 1.0.0                  570.1  198.4    207.1  282.9   836.9   419.1
ghostty 1.4.0                524.8  150.5    164.7  192.8   843.1   375.2
kitty 1.0.0 + domain         280.3  142.6    127.0  167.4   600.5   263.6
foot 1.28.0                  306.6  101.9    64.4   328.5   496.7   259.6
alacritty 0.17.0             161.9  119.6    79.4   239.7   421.8   204.5
ptyxis 50.1                  280.1  97.8     40.0   148.7   263.2   165.9
wezterm 20260716             32.5   39.0     15.2   45.6    272.1   80.9
konsole 26.08.3              47.3   64.6     46.3   113.1   31.8    60.6
xterm 411                    62.1   45.8     < 2.8  59.0    118.5   < 57.6
alacritty 0.17.0 + tmux 3.8  57.1   9.3      25.2   35.9    56.0    36.7
===========================  =====  =======  =====  ======  ======  =======

In this table, each column represents different types of data. The CSI column
is for data consisting of a mix of typical formatting escape codes and some
ASCII only text. The Colors column is for text where every character has
a different 24-bit color. Full results, including all the benchmarks, for the
four fastest terminals are below.

.. tab-set::

   .. tab-item:: kitty

      =================  =====  =======  ========  =========
      Benchmark          MB/s   Cells/s  Time (s)  Data (MB)
      =================  =====  =======  ========  =========
      ascii              570.1  572.4 M  0.70      399
      unicode            198.4  114.8 M  3.49      692
      scrollback         416.0  417.7 M  0.96      399
      render             549.6  551.8 M  0.73      399
      bidi               530.7  532.8 M  0.75      399
      indic              142.3  -        8.66      1233
      unique_unicode     89.8   -        9.74      875
      csi                207.1  -        2.41      500
      long_escape_codes  852.5  -        4.60      3920
      truecolor_text     282.9  -        3.54      1000
      palette16_text     347.9  -        2.87      1000
      halfblocks         403.1  -        2.48      1001
      images             836.9  -        3.19      2667
      =================  =====  =======  ========  =========

   .. tab-item:: ghostty

      =================  =====  =======  ========  =========
      Benchmark          MB/s   Cells/s  Time (s)  Data (MB)
      =================  =====  =======  ========  =========
      ascii              524.8  526.9 M  0.76      399
      unicode            150.5  87.1 M   4.60      692
      scrollback         385.7  387.3 M  1.04      399
      render             413.6  415.2 M  0.97      399
      bidi               413.3  414.9 M  0.97      399
      indic              91.8   -        13.44     1233
      unique_unicode     65.8   -        13.30     875
      csi                164.7  -        3.04      500
      long_escape_codes  841.2  -        4.66      3920
      truecolor_text     192.8  -        5.19      1000
      palette16_text     260.1  -        3.84      1000
      halfblocks         199.1  -        5.03      1001
      images             843.1  -        3.16      2667
      =================  =====  =======  ========  =========

   .. tab-item:: foot

      =================  =====  =======  ========  =========
      Benchmark          MB/s   Cells/s  Time (s)  Data (MB)
      =================  =====  =======  ========  =========
      ascii              306.6  307.8 M  1.30      399
      unicode            101.9  59.0 M   6.79      692
      scrollback         305.3  306.6 M  1.31      399
      render             285.9  287.0 M  1.40      399
      bidi               286.8  287.9 M  1.39      399
      indic              87.8   -        14.05     1233
      unique_unicode     11.5   -        76.17     875
      csi                64.4   -        7.76      500
      long_escape_codes  281.1  -        13.95     3920
      truecolor_text     328.5  -        3.04      1000
      palette16_text     327.0  -        3.06      1000
      halfblocks         301.5  -        3.32      1001
      images             496.7  -        5.37      2667
      =================  =====  =======  ========  =========

   .. tab-item:: alacritty

      =================  =====  =======  ========  =========
      Benchmark          MB/s   Cells/s  Time (s)  Data (MB)
      =================  =====  =======  ========  =========
      ascii              161.9  162.5 M  2.47      399
      unicode            119.6  69.2 M   5.79      692
      scrollback         82.5   82.8 M   4.84      399
      render             159.0  159.6 M  2.51      399
      bidi               159.3  159.9 M  2.51      399
      indic              127.1  -        9.70      1233
      unique_unicode     60.5   -        14.47     875
      csi                79.4   -        6.29      500
      long_escape_codes  159.6  -        24.57     3920
      truecolor_text     239.7  -        4.17      1000
      palette16_text     239.4  -        4.18      1000
      halfblocks         258.1  -        3.88      1001
      images             421.8  -        6.32      2667
      =================  =====  =======  ========  =========

.. note::

   The benchmark kitten suppresses actual rendering, to better focus on parser
   speed, except in its ``render`` and ``bidi`` benchmarks. However, modern
   terminals typically render asynchronously, therefore the numbers from those
   benchmarks are not really useful for comparison, as it is just a game about how much
   input to *batch* before rendering the next frame.

.. note::

   iTerm2 and Terminal.app are left out as they do not run under Linux. ptyxis
   uses the same VTE terminal widget as GNOME Terminal. Alacritty+tmux is
   included to show the effect of putting a terminal multiplexer into the mix
   and because alacritty isn't remotely comparable to any of the other
   terminals feature wise without tmux. kitty + domain is kitty running the
   benchmark in a :doc:`domain </kittens/daemon>` on the same computer, which
   keeps programs running when kitty quits, as tmux does, at a much lower cost.

.. note::

   Each benchmark was given a maximum of 180 seconds per terminal. xterm did
   not complete the CSI benchmark in that time, so its number for that
   benchmark is an upper bound. konsole did not complete the unique_unicode
   benchmark in that time. The Images column is only meaningful for
   terminals that support the :doc:`kitty graphics protocol
   <graphics-protocol>`, other terminals simply discard the image data.

.. note::

   Terminals that do not support the `Synchronized update
   <https://gitlab.com/gnachman/iterm2/-/wikis/synchronized-updates-spec>`__
   escape code used to suppress rendering, render while the benchmark is running,
   which lowers their numbers.


Energy usage
^^^^^^^^^^^^^^^^^

Sadly, I do not have the infrastructure to measure actual energy usage so CPU
usage will have to stand in for it. Here are some CPU usage numbers for the
task of scrolling a file continuously in :program:`less`. The CPU usage is for
the terminal process and X together and is measured using :program:`htop`. The
measurements are taken at the same font and window size for all terminals on a
``Intel(R) Core(TM) i7-4820K CPU @ 3.70GHz`` CPU with a ``Advanced Micro
Devices, Inc. [AMD/ATI] Cape Verde XT [Radeon HD 7770/8760 / R7 250X]`` GPU.

==============   =========================
Terminal         CPU usage (X + terminal)
==============   =========================
|kitty|          6 - 8%
xterm            5 - 7% (but scrolling was extremely janky)
termite          10 - 13%
urxvt            12 - 14%
gnome-terminal   15 - 17%
konsole          29 - 31%
==============   =========================

As you can see, |kitty| uses much less CPU than all terminals, except xterm, but
its scrolling "smoothness" is much better than that of xterm (at least to my,
admittedly biased, eyes).

Instrumenting kitty
-----------------------

To profile kitty performance on Linux, first install ``perf`` and run::

    sudo setcap cap_sys_admin,cap_sys_ptrace,cap_syslog=ep /usr/bin/perf

Then build kitty with::

    make profile

Finally get benchmark and profiling results using::

    ./benchmark.py --perf

