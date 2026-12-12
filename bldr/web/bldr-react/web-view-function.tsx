import { castToError } from 'starpc'
import { constantBackoff, retryWithAbort } from '@aptre/bldr'
import { BldrComponent } from './bldr-component.js'
import { FunctionComponent } from './function-component.js'
import { resolveViewModule } from './view-loader.js'
import { loadWebViewScriptModule } from './web-view-module-loader.js'

// IFunctionComponentContainerProps are props for FunctionComponentContainer.
export interface IFunctionComponentContainerProps {
  // scriptPath is the function component script path to render.
  scriptPath: string
  // componentProps is an optional props message to the component.
  componentProps?: Uint8Array
  // onReady is called when the component is ready.
  onReady?: () => void
}

// IFunctionComponentContainerState is state for FunctionComponentContainer.
interface IFunctionComponentContainerState {
  // loadError is an error caught while loading the script.
  loadError?: Error
}

// FunctionComponentContainer imports and initializes a FunctionComponent script.
export class FunctionComponentContainer extends BldrComponent<
  IFunctionComponentContainerProps,
  IFunctionComponentContainerState
> {
  // scriptPath is the path to the script to render.
  private scriptPath: string
  // divRef is the ref to the parent div for the function component.
  private divRef?: HTMLDivElement
  // functionComponent is the imported function component.
  private functionComponent?: FunctionComponent
  // functionComponentRelease releases the instantiated function component.
  private functionComponentRelease?: () => void
  // updateTimeout asynchronously applies the update() changes.
  // The timeout fixes a React error when unmounting during a ref callback.
  private updateTimeout?: NodeJS.Timeout
  // unsubscribeViewHandle detaches from live view handle updates.
  private unsubscribeViewHandle?: () => void

  constructor(props: IFunctionComponentContainerProps) {
    super(props)
    this.scriptPath = ''
    this.state = {}
    this.abortController = new AbortController()
  }

  public componentDidMount() {
    this.setScriptPath(this.props.scriptPath)
  }

  // setScriptPath sets the script path.
  public setScriptPath(scriptPath: string) {
    // Ignore redundant path assignments and release any previous live handle.
    if (scriptPath === this.scriptPath) {
      return
    }
    this.unsubscribeViewHandle?.()
    delete this.unsubscribeViewHandle
    this.scriptPath = scriptPath
    if (scriptPath.length === 0) {
      this.update(undefined, this.divRef)
      return
    }

    // Load the script and subscribe to live view updates when a handle is returned.
    retryWithAbort(
      this.abortController.signal,
      async () => {
        // Load the module and unwrap a live view handle when present.
        const raw = await loadWebViewScriptModule(this.scriptPath)
        const { namespace, handle } = resolveViewModule<{
          default?: unknown
        }>(raw)
        const applyNamespace = (mod: { default?: unknown }) => {
          if (mod?.default && typeof mod.default === 'function') {
            this.setState({ loadError: undefined })
            this.update(mod.default as FunctionComponent, this.divRef)
            return
          }
          console.error(
            'expected default exported function for script',
            this.scriptPath,
            mod?.default,
          )
          throw new Error(
            'expected default exported function for script: ' + this.scriptPath,
          )
        }
        applyNamespace(namespace)

        // Subscribe to live handle updates so F2 remounts this function view.
        if (handle) {
          this.unsubscribeViewHandle?.()
          this.unsubscribeViewHandle = handle.subscribe(() => {
            try {
              applyNamespace(handle.getNamespace())
            } catch (err) {
              this.setState({
                loadError: castToError(
                  err,
                  'error updating script: ' + this.scriptPath,
                ),
              })
            }
          })
        }
      },
      {
        backoffFn: constantBackoff(1000),
        errorCb: (err) => {
          this.setState({
            loadError: castToError(
              err,
              'error loading script: ' + this.scriptPath,
            ),
          })
        },
      },
    )
  }

  public componentWillUnmount() {
    this.unsubscribeViewHandle?.()
    delete this.unsubscribeViewHandle
    super.componentWillUnmount()
    this.update(this.functionComponent, undefined)
  }

  public render() {
    if (this.state.loadError) {
      return (
        <>
          Error: {this.state.loadError.message}
          <br />
        </>
      )
    }

    if (!this.functionComponent) {
      return <div>Loading…</div>
    }

    return (
      <div
        style={{
          width: '100%',
          height: '100%',
          position: 'relative',
          overflow: 'hidden',
        }}
        ref={(ref) => this.update(this.functionComponent, ref || undefined)}
      />
    )
  }

  // update updates the function component and/or div-ref field.
  private update(functionComponent?: FunctionComponent, ref?: HTMLDivElement) {
    if (this.functionComponent === functionComponent && this.divRef === ref) {
      // The function component and div-ref field are unchanged.
      return
    }
    if (this.updateTimeout !== undefined) {
      clearTimeout(this.updateTimeout)
      delete this.updateTimeout
    }
    this.divRef = ref
    this.functionComponent = functionComponent
    this.updateTimeout = setTimeout(() => {
      delete this.updateTimeout
      if (this.functionComponentRelease) {
        this.functionComponentRelease()
        delete this.functionComponentRelease
      }
      if (this.functionComponent && this.divRef && this.context) {
        this.functionComponentRelease = this.functionComponent(
          this.context,
          this.divRef,
          this.props.componentProps,
        )
        if (this.props.onReady) {
          this.props.onReady()
        }
      }
    })
  }
}
