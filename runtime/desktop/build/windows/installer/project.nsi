Unicode true

# The installer of the desktop shell, for one user and without administrator rights. package.ps1 builds it.
#
# It started as the Wails template (pkg/buildassets/build/windows/installer/project.nsi in the Wails module). What
# differs: it only installs per user, it waits for a running Albiagent to be closed, it finds the folder of an earlier
# install, and its uninstaller deletes the files it installed instead of the whole folder.
#
# wails_tools.nsh is written by `wails build` from wails.json on every build. It defines the INFO_* values,
# PRODUCT_EXECUTABLE, UNINST_KEY and the wails.* macros used here.
!include "wails_tools.nsh"

!ifndef WAILS_INSTALL_SCOPE
    !error "This installer is per user. Build it with: wails build -nsis -installscope user"
!endif

# Windows wants four numeric parts here, so INFO_PRODUCTVERSION must be X.Y.Z without a pre-release suffix.
VIProductVersion "${INFO_PRODUCTVERSION}.0"
VIFileVersion    "${INFO_PRODUCTVERSION}.0"

VIAddVersionKey "CompanyName"     "${INFO_COMPANYNAME}"
VIAddVersionKey "FileDescription" "${INFO_PRODUCTNAME} Installer"
VIAddVersionKey "ProductVersion"  "${INFO_PRODUCTVERSION}"
VIAddVersionKey "FileVersion"     "${INFO_PRODUCTVERSION}"
VIAddVersionKey "LegalCopyright"  "${INFO_COPYRIGHT}"
VIAddVersionKey "ProductName"     "${INFO_PRODUCTNAME}"

ManifestDPIAware true

!include "MUI.nsh"

!define MUI_ICON "..\icon.ico"
!define MUI_UNICON "..\icon.ico"
!define MUI_FINISHPAGE_NOAUTOCLOSE
!define MUI_ABORTWARNING

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

Name "${INFO_PRODUCTNAME}"
OutFile "..\..\bin\${INFO_PROJECTNAME}-${ARCH}-installer.exe"
InstallDir "$LOCALAPPDATA\Programs\${INFO_PRODUCTNAME}"
# An upgrade goes where the last install went. Without this, someone who picked another folder would get a second copy
# in the default one, and the first could no longer be uninstalled.
InstallDirRegKey HKCU "${UNINST_KEY}" "InstallLocation"
ShowInstDetails show

# Windows does not let a running program be replaced or deleted, and refuses to open its file for writing.
!macro albiagent.waitUntilClosed
    albiagent_check:
        IfFileExists "$INSTDIR\${PRODUCT_EXECUTABLE}" 0 albiagent_closed
        ClearErrors
        FileOpen $0 "$INSTDIR\${PRODUCT_EXECUTABLE}" a
        IfErrors albiagent_running
        FileClose $0
        Goto albiagent_closed
    albiagent_running:
        MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION \
            "${INFO_PRODUCTNAME} is still running. Close it, then choose Retry." \
            /SD IDCANCEL IDRETRY albiagent_check
        Abort "${INFO_PRODUCTNAME} is still running."
    albiagent_closed:
!macroend

Function .onInit
    !insertmacro wails.checkArchitecture
FunctionEnd

Section
    !insertmacro wails.setShellContext
    !insertmacro albiagent.waitUntilClosed

    !insertmacro wails.webview2runtime

    SetOutPath $INSTDIR

    !insertmacro wails.files

    CreateShortcut "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"
    CreateShortcut "$DESKTOP\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"

    !insertmacro wails.associateFiles
    !insertmacro wails.associateCustomProtocols

    !insertmacro wails.writeUninstaller
    WriteRegStr HKCU "${UNINST_KEY}" "InstallLocation" "$INSTDIR"
SectionEnd

Section "uninstall"
    !insertmacro wails.setShellContext
    !insertmacro albiagent.waitUntilClosed

    # What WebView2 keeps for the window (theme, sidebar). The vault, providers.json and the sessions are in
    # $APPDATA\albiagent, shared with the command line, and stay.
    RMDir /r "$APPDATA\${PRODUCT_EXECUTABLE}"

    Delete "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk"
    Delete "$DESKTOP\${INFO_PRODUCTNAME}.lnk"

    !insertmacro wails.unassociateFiles
    !insertmacro wails.unassociateCustomProtocols

    # Not RMDir /r $INSTDIR, as in the Wails template: the folder is the user's choice and may hold other files.
    # Without /r it is only removed when empty.
    Delete "$INSTDIR\${PRODUCT_EXECUTABLE}"
    !insertmacro wails.deleteUninstaller
    RMDir "$INSTDIR"
SectionEnd
