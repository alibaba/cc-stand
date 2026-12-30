import type { PlaybackScript } from "./types"

export interface DemoPlayerSnapshot {
  script: PlaybackScript
  stepIndex: number
  playing: boolean
  exploring: boolean
  speed: number
}

type Presenter = (script: PlaybackScript, stepIndex: number) => void

export class DemoPlayer {
  private snapshot: DemoPlayerSnapshot
  private listeners = new Set<() => void>()
  private timer: ReturnType<typeof setTimeout> | null = null

  constructor(scripts: PlaybackScript[], private present: Presenter) {
    if (!scripts.length) throw new Error("Demo player requires at least one script")
    this.snapshot = { script: scripts[0], stepIndex: 0, playing: false, exploring: false, speed: 1 }
  }

  getSnapshot = () => this.snapshot

  subscribe = (listener: () => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  private emit() {
    this.listeners.forEach((listener) => listener())
  }

  private schedule() {
    if (this.timer) clearTimeout(this.timer)
    this.timer = null
    if (!this.snapshot.playing) return
    if (this.snapshot.stepIndex >= this.snapshot.script.steps.length - 1) {
      this.pause()
      return
    }
    this.timer = setTimeout(() => {
      const stepIndex = this.snapshot.stepIndex + 1
      const playing = stepIndex < this.snapshot.script.steps.length - 1
      this.snapshot = { ...this.snapshot, stepIndex, playing }
      this.present(this.snapshot.script, stepIndex)
      this.emit()
      this.schedule()
    }, 2600 / this.snapshot.speed)
  }

  play() {
    if (this.snapshot.playing) return
    if (this.snapshot.stepIndex >= this.snapshot.script.steps.length - 1) {
      this.snapshot = { ...this.snapshot, stepIndex: 0 }
      this.present(this.snapshot.script, 0)
    }
    this.snapshot = { ...this.snapshot, playing: true, exploring: false }
    this.emit()
    this.schedule()
  }

  pause() {
    if (this.timer) clearTimeout(this.timer)
    this.timer = null
    if (!this.snapshot.playing) return
    this.snapshot = { ...this.snapshot, playing: false }
    this.emit()
  }

  goTo(stepIndex: number) {
    this.pause()
    const next = Math.max(0, Math.min(stepIndex, this.snapshot.script.steps.length - 1))
    this.snapshot = { ...this.snapshot, stepIndex: next, exploring: false }
    this.present(this.snapshot.script, next)
    this.emit()
  }

  next() { this.goTo(this.snapshot.stepIndex + 1) }
  previous() { this.goTo(this.snapshot.stepIndex - 1) }
  reset() { this.goTo(0) }
  jump() { this.present(this.snapshot.script, this.snapshot.stepIndex) }

  setSpeed(speed: number) {
    this.snapshot = { ...this.snapshot, speed }
    this.emit()
    this.schedule()
  }

  explore() {
    this.pause()
    if (this.snapshot.exploring) return
    this.snapshot = { ...this.snapshot, exploring: true }
    this.emit()
  }

  selectScript(scripts: PlaybackScript[], id: string, initialStep = 0) {
    const script = scripts.find((entry) => entry.id === id)
    if (!script) return
    this.pause()
    const stepIndex = Math.max(0, Math.min(initialStep, script.steps.length - 1))
    this.snapshot = { ...this.snapshot, script, stepIndex, exploring: false }
    this.present(script, stepIndex)
    this.emit()
  }
}
