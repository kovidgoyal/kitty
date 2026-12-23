kitty
==========================================================

*If you live in the terminal, kitty is made for YOU!*

The fast, feature-rich, GPU based terminal emulator.

.. toctree::
    :hidden:

    quickstart
    overview
    faq
    support
    sessions
    Persistent windows <kittens/daemon>
    performance
    changelog
    integrations
    protocol-extensions
    custom-shaders
    press-mentions


.. tab-set::

   .. tab-item:: Fast

      * Uses GPU and SIMD vector CPU instructions for :doc:`best in class performance <performance>`
      * Uses threaded rendering for :iss:`absolutely minimal latency <2701#issuecomment-636497270>`
      * Performance tradeoffs can be :ref:`tuned <conf-kitty-performance>`

   .. tab-item:: Capable

      * Graphics, with :doc:`images and animations <graphics-protocol>`
      * Ligatures, emoji with :opt:`per glyph font substitution <symbol_map>` and :doc:`variable fonts and font features </kittens/choose-fonts>`
      * :term:`Hyperlinks<hyperlinks>`, with :doc:`configurable actions <open_actions>`

   .. tab-item:: Scriptable

      * Control from :doc:`scripts or the shell <remote-control>`
      * Extend with :ref:`kittens <kittens>` using the Python language
      * Use :ref:`startup sessions <sessions>` to specify working environments

   .. tab-item:: Composable

      * Programmable tabs, :ref:`splits <splits_layout>` and multiple :doc:`layouts <layouts>` to manage windows
      * Browse the :ref:`entire history <scrollback>` or the :sc:`output from the last command <show_last_command_output>`
        comfortably in pagers and editors
      * Edit or download :doc:`remote files <kittens/remote_file>` in an existing SSH session
      * :doc:`Keep programs running <kittens/daemon>` when kitty quits or the SSH connection is lost, no multiplexer needed

   .. tab-item:: Cross-platform

      * Linux
      * macOS
      * Various BSDs

   .. tab-item:: Innovative

      Pioneered various extensions to move the entire terminal ecosystem forward

      * :doc:`graphics-protocol`
      * :doc:`keyboard-protocol`
      * Lots more in :doc:`protocol-extensions`


To get started see :doc:`quickstart`.

.. only:: dirhtml

   .. include:: intro_vid.rst
