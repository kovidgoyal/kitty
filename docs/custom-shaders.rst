Custom Shaders
===================

.. versionadded:: 0.49.0

.. highlight:: conf

Custom shaders in kitty are event driven and allow for all manner of visual
effects from the fun and blingy to useful visual aides. Users can write their
own custom shaders or use some from the large set that ship with kitty.
Browse the categories below to watch some custom shaders that ship with kitty in
action. To use a custom shader add :opt:`custom_shaders` to :file:`kitty.conf`,
for example::

    custom_shaders inside-the-matrix

You can see the code for the custom shaders that ship with kitty :repo_folder:`here
<kitty/shaders/custom>`.

.. role:: small-dim(raw)
   :format: html
   :class: sd-text-muted small code literal

.. highlight:: hlsl

Cursor trails
----------------

You must have enabled cursor trails with something like ``cursor_trail 1`` in :file:`kitty.conf` for
these shaders to take effect.

When the cursor moves quickly, the trail can appear to hop from place to place
instead of gliding. The ``cursor-trail-motion-blur`` shader smooths this out
the way a camera does, by blurring the trail slightly along the direction it
is moving, and it also smooths the trail's jagged edges. Enable it with
:code:`custom_shaders cursor-trail-motion-blur`. The options it supports are
explained at the top of the :repo_file:`shader file
<kitty/shaders/custom/cursor-trail-motion-blur.slang>`.

The ``cursor-trail-railgun``, ``cursor-trail-torpedo`` and
``cursor-trail-pixiedust`` shaders make particles fly off the cursor as it
moves, in the style of `neovide <https://neovide.dev>`__. You can change the
size, speed, color, lifetime, etc. of the particles, as explained at the top of
the :repo_file:`shader file <kitty/shaders/custom/cursor-trail-particles.slang>`.

.. include:: generated/custom-shaders-cursor-trails.rst

Animated backgrounds
---------------------

.. include:: generated/custom-shaders-backgrounds.rst

Mouse effects
---------------

.. include:: generated/custom-shaders-mouse.rst

Navigation
---------------

.. include:: generated/custom-shaders-navigation.rst

Bell effects
---------------

These shaders run when a bell (the BEL character) is received in a window.
The ``screen-shake`` shader shakes only the window in which the bell occurred,
other windows in the tab are left alone. Use ``screen-shake-random`` for a
jittery shake in random directions instead of side to side. The amount, speed
and style of the shake can be changed, as explained at the top of the
:repo_file:`shader file <kitty/shaders/custom/screen-shake.slang>`.

To shake the window whenever a shell command fails, have your shell print a
bell character when the last command exits with an error.

.. highlight:: sh

.. tab-set::

   .. tab-item:: zsh

        Add the following to :file:`~/.zshrc`::

            autoload -Uz add-zsh-hook
            bell_on_error() { local s=$?; (( s )) && printf '\a'; return $s }
            add-zsh-hook precmd bell_on_error

   .. tab-item:: bash

        Add the following to :file:`~/.bashrc`::

            bell_on_error() { local s=$?; (( s )) && printf '\a'; return $s; }
            PROMPT_COMMAND="bell_on_error${PROMPT_COMMAND:+; $PROMPT_COMMAND}"

   .. tab-item:: fish

        Add the following to :file:`~/.config/fish/config.fish`::

            function bell_on_error --on-event fish_postexec
                test $status -ne 0; and printf '\a'
            end


.. highlight:: hlsl

.. include:: generated/custom-shaders-bell.rst

Progress bars
-----------------

Programs can report their progress with the OSC 9;4 escape code, which
kitty shows as a progress bar along the edge of the window, see
:opt:`progress_bar`. Shaders can draw these bars instead, see
:ref:`custom_shader_windows`.

.. include:: generated/custom-shaders-progress.rst

Retro Terminals
-----------------

.. include:: generated/custom-shaders-retro.rst

Customising and composing shaders
-----------------------------------

While you can always customise the shader by editing the shader itself, this is
overkill. Often shaders declare parameters that you can tune to customise their
appearance. If you open the shader file such parameters are often declared near
the top as ``static const`` variables. You can customise these using pipeline
files without needing to edit the shader itself. You can also compose multiple
shaders to create sophisticated effects via pipeline files. Pipeline files are
explored in :ref:`full detail below <custom_shader_pipeline>`, here we will see a quick example to get you
started::

    startgroup
        animation_step 0
        var float4 TINT = float4(0, 0.8, 0.6, 1)
        shaders crt
    endgroup

    startgroup
        animation_start os-window-focus-in | user-activity
        animation_stop os-window-focus-out | user-idle
        shaders spotlight
    endgroup

This pipeline combines two shaders, the ``crt`` shader and the ``spotlight`` on
mouse shader. In the first group we have the crt shader and its color has been
customised. As it is a static effect, ``animation_step 0`` stops it from causing
periodic redraws. The second group defines the spotlight shader and specifies
exactly when the spotlight animation should start and stop.

.. _custom_shader_mappings:

Controlling shaders with key presses
^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^

Groups can respond to events you send from a mapping in :file:`kitty.conf`
using the :ac:`shader_event` action. Such events are named in the pipeline
with a ``user:`` prefix. For example, to show the spotlight for a couple of
seconds when you press :kbd:`F1`, so that you can find the mouse pointer,
create the pipeline file :file:`shaders/find-pointer.pipeline` in the kitty config
directory with::

    startgroup
        animation_start user:find-pointer
        animation_stop 2000
        shaders spotlight
    endgroup

and in :file:`kitty.conf`::

    custom_shaders find-pointer
    map f1 shader_event find-pointer

Use ``animation_toggle`` to turn an effect on with one press and off with the
next::

    startgroup
        animation_toggle user:crt
        animation_step 0
        shaders crt
    endgroup

Here ``map f2 shader_event crt`` toggles the ``crt`` effect. Events are sent to
the active OS window, use ``map f2 shader_event crt all`` to send them to all OS
windows. You can also send them from scripts with remote control, for example:
``kitten @ action shader_event crt``. Groups that are not active are not drawn
at all, so an effect that is turned off costs nothing.

As another example, to blend inactive windows toward gray instead of black, save the
following as :file:`shaders/dim-gray.pipeline` in your kitty config directory and
set ``custom_shaders dim-gray`` and ``inactive_text_alpha 1`` in :file:`kitty.conf`::

    startgroup
        animation_step 0
        var float HIGHLIGHT_INTENSITY = 0
        var float BORDER_WIDTH = 0
        var float INACTIVE_DIM = 0.74
        var float3 INACTIVE_DIM_COLOR = float3(0.2158605)
        var bool DIM_CENTRAL_AREA_ONLY = true
        var bool INCLUDE_WINDOW_PADDING = true
        shaders focus-highlight
    endgroup

This uses the same shader as ``dim-inactive-windows``. ``INACTIVE_DIM`` is the
fraction of the original color retained: ``0.74`` blends in 26% of the target
color. ``INACTIVE_DIM_COLOR`` is in linear RGB; ``0.2158605`` corresponds to
sRGB ``#808080``. The default target is black, preserving the existing dimming
effect. The two optional flags preserve the tab bar and include the active
window's title bar, margin, border and padding in its unchanged area. Explicit cell backgrounds
and images are blended together with text, while transparency and colors reported to
terminal applications are preserved. ``animation_step 0`` makes this static
effect redraw only when content or shader events change.


Anatomy of a custom shader
----------------------------

Shaders in kitty are written in `slang <https://shader-slang.org/>`__
which is a shading language that compiles down to the actual shading language
used by the underlying platform. A custom shader consists of two parts: the
actual shader, which is basically a single function that takes an input color
and some input uniforms and textures and outputs the resulting color. Secondly,
a *pipeline* file, which is responsible for specifying how
different custom shaders are grouped together, how they render, what animation
trigger events they respond to, etc. The two parts are described below.

Custom shaders are run at the very end of the kitty rendering pipeline, when
everything else has already been rendered. Note that all colors are in the
linear RGB color space and co-ordinates are in the traditional UV co-ordinate
system with its origin in the lower left corner and Y increasing upwards.

.. _custom_shader_load_order:

How shaders are loaded
^^^^^^^^^^^^^^^^^^^^^^^^^^

When you set the :opt:`custom_shaders XXX <custom_shaders>` setting in :file:`kitty.conf` kitty
tries to load a pipeline file with that name and if no pipeline file is found
but a shader with that name is found instead, it is loaded with a default
pipeline file. Loading of pipeline files takes place in the following order:

#. If the specified pipeline file is an absolute path, it is loaded directly.
   A leading :file:`~` and environment variables are expanded.
#. If a relative path it is loaded from the :file:`shaders` sub-directory
   inside the kitty config directory
#. It is looked for amongst the custom shaders shipped with kitty
#. A default pipeline file is constructed

The :file:`.pipeline` extension is added automatically if not present. If the
name ends with :file:`.slang`, no pipeline file is looked for and the shader is
loaded directly, which is useful when a pipeline and a shader have the same name.

The shaders that a pipeline references are first looked for in the directory
from which the pipeline file is loaded, then they follow the same order as for
pipeline files. For shaders, the name is first tried exactly as specified and
then with the :file:`.slang` extension added.

The shader part
^^^^^^^^^^^^^^^^^

This is in a :file:`.slang` file. It must define a function called
``fragment_main()`` whose signature is:

.. literalinclude:: ../kitty/shaders/custom/sample.slang
   :start-after: START_FUNCTION_SIGNATURE
   :end-before: END_FUNCTION_SIGNATURE

The two structs passed into this function have the definition shown below:

.. literalinclude:: ../kitty/shaders/custom/types.slang
   :start-at: public struct KittyCustomShaderData {
   :end-before: END_TYPES_DEFINITION

Shaders take their inputs and use them to transform the color as they see fit.

.. _custom_shader_windows:

Information about all visible windows
_________________________________________

``KittyCustomShaderData`` describes only the active window. The geometry and
state, such as OSC 9;4 progress, of every visible window in the active tab is
available via ``t.windows``. For example, to tint every window that is showing
a progress bar::

    public float4
    fragment_main(float4 color, KittyTextures t, KittyCustomShaderData d) {
        int idx = t.windows.window_at(t.pos);
        if (idx < 0) return color;
        KittyWindow w = t.windows.get(uint(idx));
        if (w.progress_state == KITTY_PROGRESS_UNSET) return color;
        return float4(lerp(color.rgb, float3(0, 0, 1), 0.2 * w.progress), color.a);
    }

While any visible window is showing progress of unknown length, and for a
second after the progress in a visible window changes, kitty keeps rendering
frames, as it would to animate its own progress bars. So pipelines that draw
progress bars can use ``animation_step 0`` and still animate them, without
redrawing continuously while the progress is not changing.

The windows are listed in the order they are drawn, bottom to top: first the
windows of the layout and docks, then the :ref:`floating windows <floats>`,
which can overlap the windows below them, see ``KittyWindow.is_floating``.
``window_at()`` returns the topmost window at a position. The area around the
contents of a floating window, its padding and border, hides the windows below
it too, so there is no window at such positions, unless padding is included.
The margin of a floating window is transparent, the windows below it are
visible there, so it is not part of it, see ``KittyWindow.frame``.

The windows are stored in a small texture, so their number is unlimited.
Finding the window at a position checks every window, so do it only once per
pixel. The texture is only created and updated for pipelines that use
``t.windows``. For a complete example, see the ``progress-bar`` shader that
comes with kitty, which you can use with ``custom_shaders progress-bar``.

.. _custom_shader_pointer_map:

Shaders that move content
__________________________

A shader that draws content somewhere other than where kitty put it, such as
the ``crt`` shader curving the screen, makes the mouse pointer and the text
under it disagree, so that clicks and selections land on the wrong cells. To
fix that, the shader can also define a function that tells kitty where the
content shown at a given position actually is::

    public float2
    pointer_map(float2 pos, KittyCustomShaderData d) {
        return warp(pos);  // the same function fragment_main() uses to sample the backbuffer
    }

``pos`` and the return value are in the same UV co-ordinates as ``t.pos``.
The function must be ``public`` and return ``float2``. kitty evaluates it on a
grid only when the pipeline is loaded and when the OS Window is resized, and
uses it to move all pointer events, so the only field of ``d`` it may use is
``d.viewport_size_pixels``. Only shaders in groups that draw to the whole
screen, that is, without ``attach``, ``output_texture``, ``viewport_pos`` or
``viewport_size``, and that are either always active or active until an event
turns them off, that is, without an ``animation_stop`` duration, are used,
since only they move content for any length of time. For a group that is
turned on and off by events, such as one using ``animation_toggle``, the
function is used only while the group is active, so a shader that moves
content can be turned on and off with a :ref:`key press
<custom_shader_mappings>`. When several shaders define it, they are applied
starting from the last one to run.

Note that :code:`d.mouse_pos` then contains the mapped position, that is, the
position of the content under the mouse before it was moved. Effects that draw
at the mouse position line up with the pointer when they run before the shader
that moves content, not after it.

.. _custom_shader_pipeline:

The pipeline part
^^^^^^^^^^^^^^^^^^^^

A pipeline file (:file:`.pipeline`) is a plain text file that controls how
one or more shaders are assembled into a rendering pipeline. Lines starting
with ``#`` are comments, as is everything after a ``#`` that is preceded by
whitespace; blank lines are ignored.

**Top-level directives** (outside any group):

``slot end``
    The rendering slot. Currently only ``end`` is supported (the shaders run
    after all of kitty's own rendering is complete). This is the default and
    can be omitted.

``textures a b persist``
    Declares which named textures the pipeline uses. List only the names you
    need — each one causes an off-screen framebuffer to be allocated. The
    available names are ``a``, ``b``, and ``persist``; see :ref:`named_textures`
    below for their semantics.

``var <type> <name> <value>``
    Sets a pipeline-level shader variable. Any ``static const``
    declaration in a shader whose name matches ``<name>`` is replaced with
    ``static const <type> <name> = <value>;`` before compilation, baking the
    value in. This is the mechanism for tuning shader parameters without
    touching the shader source. Supported types are ``int``, ``uint``,
    ``float``, ``double``, ``bool`` and their vector variants (``float2``,
    ``float3``, ``float4``, ``int2``, etc.). Pipeline-level variables apply to
    every group; group-level ``var`` directives (see below) take precedence
    within that group.

.. _pipeline_groups:

Groups
_________________

A group is the unit of rendering. Each group runs a chain of shaders in
sequence, with the output color of one shader feeding as the input ``color``
to the next. A pipeline may contain up to 16 groups.

.. code-block:: none

    startgroup
        shaders <name1> [name2 …]
        # optional per-group settings
    endgroup

Directives inside a group:

``shaders <name> [name …]``
    One or more shader names to run in order. Shaders are searched for first
    in the directory containing the pipeline file, then in the :file:`shaders/`
    subdirectory of the kitty config directory, then among the shaders shipped
    with kitty. Absolute paths, including ones starting with :file:`~`, are
    loaded directly.

``var <type> <name> <value>``
    Same as the top-level ``var`` but scoped to this group. Merged with
    pipeline-level vars; the group value wins on conflict.

``viewport_pos <x> <y>``
    The bottom-left corner of this group's rendering region, expressed as
    unit floats in UV coordinates (0,0 = bottom-left of the screen, 1,1 =
    top-right). Defaults to ``0 0``. The final group must use this default,
    since it always covers the full screen. Non-default values are rejected.

``viewport_size <w> <h>``
    The width and height of the rendering region as unit floats. Defaults to
    ``1 1``. The final group must use this default; non-default values are rejected.

``output_texture <name>``
    Where the group writes its output. The default (``default``) ping-pongs
    the backbuffer: the rendered result becomes the new backbuffer that
    subsequent groups read from ``t.backbuffer``. Setting this to ``a``,
    ``b``, or ``persist`` instead writes into the corresponding named texture;
    the backbuffer is left unchanged for the next group. The final group must
    always use the default output.

``animation_start <event>[|<event> …]``
    Events that trigger the start of this group's animation. Multiple events
    are separated by ``|``. A group with neither this nor ``animation_toggle``
    nor ``attach`` runs on every frame unconditionally. See *Animation events*
    below for the full list.

``animation_stop <token>[|<token> …]``
    When to stop the animation. Tokens are separated by ``|`` and may be:

    * An event name — the animation stops when that event fires.
    * An integer — a duration in **milliseconds** after which the animation
      automatically stops. Unless ``animation_duration`` is set, the
      ``animation_progress`` value will smoothly reach ``1.0`` at that point.
    * ``never`` — the animation runs indefinitely until an explicit stop event.

    When ``animation_stop`` is omitted kitty uses
    :opt:`cursor_stop_blinking_after` as the duration.

``animation_curve <curve>``
    A CSS easing function that maps raw elapsed time to the ``animation_progress``
    value delivered to the shader. Supported values:

    * Named curves: ``linear``, ``ease``, ``ease-in``, ``ease-out``,
      ``ease-in-out``, ``step-start``, ``step-end``
    * ``cubic-bezier(x1, y1, x2, y2)``
    * ``linear(p0, p1[, …])``
    * ``steps(n, start|end)``

    Defaults to a linear mapping (no easing).

``animation_duration <ms>``
    How many milliseconds the ``animation_progress`` value takes to go from
    ``0.0`` to ``1.0`` after the animation starts. It then stays at ``1.0``
    until the animation stops. This is useful for effects that should fade in
    and then stay on, for example ones turned on by ``animation_toggle``.
    Defaults to the ``animation_stop`` duration. Note that groups with no stop
    duration, such as those using ``animation_stop never`` or only
    ``animation_toggle``, always have an ``animation_progress`` of ``0.0``
    unless this is set.

``animation_reverse yes|no|<ms>``
    Whether to play the animation in reverse when it stops, for any reason,
    instead of turning the group off immediately. The group then stays active
    while ``animation_progress`` goes back down to ``0.0``, using the same
    ``animation_curve``, and turns off once it gets there. With ``yes`` this
    takes as long as ``animation_duration``, a number sets the time in
    milliseconds instead. If the animation is stopped before
    ``animation_progress`` reaches ``1.0`` it goes back down from wherever it
    was, and if it is started again while going back down, it goes up again
    from wherever it was. Stop events are ignored while playing in reverse.
    Defaults to ``no``. For example, to fade the ``crt`` effect in and out
    over half a second when toggling it::

        startgroup
            animation_toggle user:crt
            animation_duration 500
            animation_reverse yes
            shaders crt
        endgroup

    Note that the ``crt`` shader does not actually use ``animation_progress``,
    you would need to modify it to do so.

``animation_loops <n>``
    How many times to play the animation forwards and in reverse when it
    stops. Can only be used together with ``animation_reverse``. After the
    first reverse finishes, ``animation_progress`` goes from ``0.0`` to
    ``1.0`` over ``animation_duration`` and immediately back down again,
    without staying at ``1.0``, until it has gone up and down ``n`` times in
    all, after which the group turns off. Stop events are ignored while
    looping, start and toggle events turn the group back on, continuing from
    the current progress. Defaults to ``1``. For example, to blink three times
    when a key is pressed, with an animation that stops as soon as it has
    risen to ``1.0``::

        startgroup
            animation_start user:blink
            animation_duration 150
            animation_stop 150
            animation_reverse yes
            animation_loops 3
            shaders my-blink-shader
        endgroup

``animation_step <ms>``
    How many milliseconds between animation frames. Lower values produce
    smoother animation at the cost of more GPU draws. Defaults to ``50`` ms
    (20 fps). Frames are never drawn faster than allowed by
    :opt:`render_interval`, which, by default, is the refresh rate of the
    monitor. Set this to ``0`` for static effects that should
    redraw only when content or shader events change, without periodic frames.
    Animation stop events and duration limits still apply.

``animation_toggle <event>[|<event> …]``
    Events that start this group's animation when it is not running and stop
    it when it is. This is mostly useful with ``user:`` events sent by the
    :ac:`shader_event` action to turn effects on and off from a mapping. A
    toggle takes precedence over start and stop events in the same frame. A
    group that has ``animation_toggle`` but neither ``animation_start`` nor
    ``animation_stop`` keeps running until it is toggled off, rather than
    stopping after :opt:`cursor_stop_blinking_after`.

``attach``
    Mark this group as *attached* to the preceding group. An attached group
    is automatically active whenever its preceding group is active, without
    needing to duplicate the ``animation_start`` / ``animation_stop``
    directives. This is the primary way to build multi-pass effects where
    several groups must activate and deactivate together. The first group in
    a pipeline cannot use ``attach``. An attached group may also carry its
    own ``animation_start`` or ``animation_toggle`` — in that case it becomes
    active when *either* condition is true (its own events or the preceding
    group being active). If an attached group has neither ``animation_start``
    nor ``animation_toggle`` of its own, it mirrors the preceding group
    exactly: it activates when that group activates and
    deactivates when that group deactivates, and has the same
    ``animation_progress`` as that group, so both groups animate in perfect
    sync. Its own ``animation_curve``, ``animation_duration`` and
    ``animation_reverse`` are ignored.

.. _named_textures:

Named textures
_________________

Named textures are additional off-screen buffers accessible to all shaders in
the pipeline via the ``KittyTextures`` struct (``t.a``, ``t.b``, ``t.persist``).

``a``, ``b``
    Scratch textures that exist for the lifetime of the pipeline. They start
    uninitialized at the start of each draw call. Their typical use is for
    intermediate rendering: a group renders into ``a`` via
    ``output_texture a``, and a later group reads ``t.a`` to combine it with
    the backbuffer.

``persist``
    Like ``a``/``b`` but survives across frames. Whatever is written to
    ``t.persist`` during frame *N* can be read back from ``t.persist`` during
    frame *N+1*. This allows effects that accumulate state over time (e.g.
    simulation steps, trails, fluid simulations). Each OS Window has its own
    ``persist`` texture. It starts out fully transparent and its contents are
    kept when the OS Window is resized, anchored at the top left corner, with
    any newly exposed area being fully transparent.

All three named textures cover the same area as the OS Window viewport and are
sampled in the same UV co-ordinate space as ``t.pos``, via the ``Sample()``
method on ``KittyTexture``. Note that the underlying GPU textures can be larger
than the viewport, since kitty grows them to fit the largest OS Window (for
``persist``, the largest size its own OS Window has had) and never shrinks
them again, so always sample via ``Sample()`` rather than using
the raw ``tex`` sampler. They must be declared in the top-level ``textures``
directive before they can be referenced. A named texture that is the output
target for the current group cannot simultaneously be sampled as input; kitty
automatically substitutes the backbuffer in that case.

**How groups chain together**

The backbuffer starts out as kitty's fully rendered terminal frame. Each group
reads from ``t.backbuffer`` and writes somewhere:

* ``output_texture default`` (the default): the group's output becomes the
  new backbuffer. The next group reads the modified pixels. This is the
  standard way to chain post-processing passes.
* ``output_texture a|b|persist``: the group writes into the named texture
  instead, leaving the backbuffer intact for the next group.

Groups with ``animation_start``, ``animation_toggle`` or ``attach`` are skipped
entirely when their animation is not active, saving GPU work. Groups without
any of these directives run on every frame.

**A minimal pipeline** — one shader, event-driven animation::

    startgroup
        animation_start pointer-left-button-press
        animation_stop 1500
        animation_curve ease-out
        animation_step 16
        shaders pond-ripple
    endgroup

**A two-group pipeline** using named textures::

    textures a

    startgroup
        shaders bloom-prepass
        output_texture a
    endgroup

    startgroup
        shaders bloom-composite
    endgroup

Here the first group renders a glow pre-pass into texture ``a``, and the
second group reads both the original backbuffer (``t.backbuffer``) and the
glow data (``t.a``) to composite the final image. Note that these shaders
aren't shipped with kitty, this is jut an illustrative example.

**A multi-pass event-driven effect** using ``attach``::

    textures a

    startgroup
        animation_start pointer-left-button-press
        animation_stop 1500
        animation_curve ease-out
        animation_step 16
        shaders ripple-prepass
        output_texture a
    endgroup

    startgroup
        attach
        animation_step 16
        shaders ripple-composite
    endgroup

The second group uses ``attach`` so it activates and deactivates in lockstep
with the first group — no need to repeat the ``animation_start`` /
``animation_stop`` / ``animation_curve`` directives. Both groups also share
the same ``animation_progress`` value so they animate in perfect sync.

Animation events
^^^^^^^^^^^^^^^^^^^

Animation events drive when groups start and stop animating. They are used in
the ``animation_start``, ``animation_stop`` and ``animation_toggle`` directives. Multiple events can
be combined with ``|`` — any one of them will trigger the action.

.. list-table::
   :header-rows: 1
   :widths: 30 70

   * - Event name
     - When it fires

   * - ``pointer-left-button-press``
     - The left mouse button is pressed inside the OS window. The click
       position is available in ``d.mouse_pos.zw``.

   * - ``os-window-focus-in``
     - The OS window gains keyboard focus. Also fires on the first frame
       immediately after the pipeline is loaded.

   * - ``os-window-focus-out``
     - The OS window loses keyboard focus.

   * - ``window-focus-in``
     - The active kitty window (pane) changes and a new window gains focus.
       The focused window's geometry is in ``d.active_window_geometry``.

   * - ``window-focus-out``
     - A kitty window (pane) loses focus.

   * - ``tab-change``
     - The active tab changes.

   * - ``bell-in-window``
     - A bell (BEL character) is received in a visible kitty window. Bells
       in windows in inactive tabs or hidden by overlays or the layout do not
       trigger this event. This fires regardless of
       :opt:`visual_bell_duration`, so a shader can be used as a replacement
       for the builtin visual bell flash, by setting that option to zero.
       The geometry of the window in which the most recent bell occurred is
       available in ``d.bell_window_geometry`` (UV co-ordinates, origin
       bottom-left; ``.xy`` = lower-left corner, ``.zw`` = width and height).
       If that window is no longer visible, for example because it was closed
       or the active tab changed, ``d.bell_window_geometry`` equals
       ``d.central_area``.

   * - ``user-activity``
     - Any keyboard or mouse input is received.

   * - ``user-idle``
     - The user has been idle (no keyboard or mouse input) long enough to
       trigger the idle threshold.

   * - ``cursor-trail-move``
     - The cursor trail begins moving (requires :opt:`cursor_trail` to be
       enabled in :file:`kitty.conf`). The trail geometry is available via
       ``d.cursor_trail_corners_x``, ``d.cursor_trail_corners_y``, and
       ``d.cursor_trail_edge``. When any group subscribes to this event,
       kitty's built-in cursor trail rendering is suppressed so the shader
       takes over completely. The built-in trail is hidden by the
       :ref:`floating windows <floats>` above the active window, as its cursor
       is. To do the same, do not draw the trail where
       ``t.windows.covers_active_window(t.pos)`` is true, as the cursor trail
       shaders that come with kitty do. Check it only for the pixels the trail
       affects, as it checks every window.

   * - ``cursor-trail-stop``
     - The cursor trail stops moving. Typically used as an ``animation_stop``
       event paired with ``cursor-trail-move`` as the start event.

   * - ``command-start``
     - A command starts running in the active window. Requires
       :ref:`shell integration <shell_integration>`. Whether a command is
       running is available in ``d.active_window_command_running`` and the
       time since it started in ``d.active_window_command_state_age``.

   * - ``command-finish``
     - A command finishes running in the active window. Requires
       :ref:`shell integration <shell_integration>`.

   * - ``alternate-screen-enter``
     - The active window switches to the alternate screen, which is used by
       full screen programs such as editors and pagers. Whether the
       alternate screen is in use is available in
       ``d.active_window_alternate_screen``.

   * - ``alternate-screen-exit``
     - The active window switches back to the main screen.

   * - ``progress-start``
     - A program in a visible window starts reporting progress with the OSC
       9;4 escape code, when no other visible window is showing progress.
       Also fires when switching tabs or the layout makes a window showing
       progress visible. Pipelines that use this event replace the builtin
       progress bars, see :opt:`progress_bar`. The state and geometry of
       every visible window is available via ``t.windows``, see
       :ref:`custom_shader_windows`.

   * - ``progress-stop``
     - No visible window is showing progress any more.

   * - ``user:<name>``
     - Sent by the :ac:`shader_event` action, typically from a mapping, see
       :ref:`custom_shader_mappings`. ``<name>`` can be any combination of
       letters, digits, underscores, hyphens and periods, up to 63 characters.
       A pipeline can use up to 44 different user events.

The command and alternate screen events only fire for changes in the active
window. Switching to another window fires ``window-focus-in`` instead, after
which ``d.active_window_command_running`` and
``d.active_window_alternate_screen`` describe the new window. For example, to
fade in an effect while a command runs and fade it out when the command
finishes::

    startgroup
        animation_start command-start
        animation_stop command-finish
        animation_duration 300
        animation_reverse yes
        shaders my-command-running-effect
    endgroup

The shader can multiply its effect by ``1 - d.active_window_alternate_screen``
to hide it while a full screen program such as an editor or a pager, even one
started by another program as with ``git log``, is running.

Note that if both a start event and a focus-out event fire in the same frame
(for example, a mouse click that simultaneously moves focus away), the
focus-out takes priority and the animation is not (re-)started.
When focus changes more than once before the OS window is next drawn, for
example, while it is hidden, only the last change counts.
