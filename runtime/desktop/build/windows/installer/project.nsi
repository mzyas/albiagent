Unicode true

# The installer of the desktop shell, for one user and without administrator rights. package.ps1 builds it.
#
# It started as the Wails template (pkg/buildassets/build/windows/installer/project.nsi in the Wails module). What
# differs: it only installs per user, it waits for any running Albiagent to be closed, it finds the folder of an
# earlier install, it measures only the files it installs for EstimatedSize, and its uninstaller deletes only what it
# installed (and leaves an active install in another folder alone).
#
# wails_tools.nsh is written by `wails build` from wails.json on every build. It defines the INFO_* values,
# PRODUCT_EXECUTABLE, UNINST_KEY and the wails.* macros used here.
!include "wails_tools.nsh"

!ifndef WAILS_INSTALL_SCOPE
    !error "This installer is per user. Build it with: wails build -nsis -installscope user"
!endif
!if "${WAILS_INSTALL_SCOPE}" != "user"
    !error "This installer is per user. Build it with: wails build -nsis -installscope user"
!endif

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

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

# Windows wants four numeric parts here, so INFO_PRODUCTVERSION must be X.Y.Z without a pre-release suffix.
# Placed after MUI_LANGUAGE so LANG_ENGLISH is defined and the installer's Details tab uses 0409 consistently.
VIProductVersion "${INFO_PRODUCTVERSION}.0"
VIFileVersion    "${INFO_PRODUCTVERSION}.0"

VIAddVersionKey /LANG=${LANG_ENGLISH} "CompanyName"     "${INFO_COMPANYNAME}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "FileDescription" "${INFO_PRODUCTNAME} Installer"
VIAddVersionKey /LANG=${LANG_ENGLISH} "ProductVersion"  "${INFO_PRODUCTVERSION}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "FileVersion"     "${INFO_PRODUCTVERSION}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "LegalCopyright"  "${INFO_COPYRIGHT}"
VIAddVersionKey /LANG=${LANG_ENGLISH} "ProductName"     "${INFO_PRODUCTNAME}"

Name "${INFO_PRODUCTNAME}"
OutFile "..\..\bin\${INFO_PROJECTNAME}-${ARCH}-installer.exe"
InstallDir "$LOCALAPPDATA\Programs\${INFO_PRODUCTNAME}"
# An upgrade goes where the last install went. Without this, someone who picked another folder would get a second copy
# in the default one, and the first could no longer be uninstalled.
InstallDirRegKey HKCU "${UNINST_KEY}" "InstallLocation"
ShowInstDetails show

# Wait until no Albiagent instance is running: check both Wails' single-instance mutex (which catches a portable zip
# or another folder's copy sharing the WebView2 profile) and whether $INSTDIR\${PRODUCT_EXECUTABLE} is write-locked.
# Mutex name matches UniqueId in runtime/desktop/main.go ("wails-app-" + UniqueId + "sim" in Wails).
!define ALBIAGENT_MUTEX "wails-app-com.mzyas.albiagent.desktopsim"

!macro albiagent.waitUntilClosed id
    albiagent_check_${id}:
        System::Call 'kernel32::OpenMutex(i 0x00100000, i 0, t "${ALBIAGENT_MUTEX}") p .r0'
        IntCmp $0 0 albiagent_mutex_clear_${id}
        System::Call 'kernel32::CloseHandle(p r0)'
        Goto albiagent_running_${id}
    albiagent_mutex_clear_${id}:
        IfFileExists "$INSTDIR\${PRODUCT_EXECUTABLE}" 0 albiagent_closed_${id}
        ClearErrors
        FileOpen $0 "$INSTDIR\${PRODUCT_EXECUTABLE}" a
        IfErrors albiagent_running_${id}
        FileClose $0
        Goto albiagent_closed_${id}
    albiagent_running_${id}:
        MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION \
            "${INFO_PRODUCTNAME} is still running. Close it, then choose Retry." \
            /SD IDCANCEL IDRETRY albiagent_check_${id}
        Abort "${INFO_PRODUCTNAME} is still running."
    albiagent_closed_${id}:
!macroend

Function .onInit
    !insertmacro wails.checkArchitecture
FunctionEnd

Section
    !insertmacro wails.setShellContext
    !insertmacro albiagent.waitUntilClosed install

    !insertmacro wails.webview2runtime

    SetOutPath $INSTDIR

    !insertmacro wails.files

    CreateShortcut "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"
    CreateShortcut "$DESKTOP\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"

    !insertmacro wails.associateFiles
    !insertmacro wails.associateCustomProtocols

    # Register the per-user uninstaller directly instead of wails.writeUninstaller, whose ${GetSize} walks all of
    # $INSTDIR recursively and would stall or report bogus sizes when the user picks a shared folder.
    WriteUninstaller "$INSTDIR\uninstall.exe"

    SetRegView 64
    WriteRegStr HKCU "${UNINST_KEY}" "Publisher"            "${INFO_COMPANYNAME}"
    WriteRegStr HKCU "${UNINST_KEY}" "DisplayName"          "${INFO_PRODUCTNAME}"
    WriteRegStr HKCU "${UNINST_KEY}" "DisplayVersion"       "${INFO_PRODUCTVERSION}"
    WriteRegStr HKCU "${UNINST_KEY}" "DisplayIcon"          "$INSTDIR\${PRODUCT_EXECUTABLE}"
    WriteRegStr HKCU "${UNINST_KEY}" "InstallLocation"      "$INSTDIR"
    WriteRegStr HKCU "${UNINST_KEY}" "UninstallString"      "$\"$INSTDIR\uninstall.exe$\""
    WriteRegStr HKCU "${UNINST_KEY}" "QuietUninstallString" "$\"$INSTDIR\uninstall.exe$\" /S"
    WriteRegDWORD HKCU "${UNINST_KEY}" "NoModify" 1
    WriteRegDWORD HKCU "${UNINST_KEY}" "NoRepair" 1

    ${GetSize} "$INSTDIR" "/M=${PRODUCT_EXECUTABLE} /S=0K /G=0" $0 $1 $2
    ${GetSize} "$INSTDIR" "/M=uninstall.exe /S=0K /G=0" $3 $1 $2
    IntOp $0 $0 + $3
    IntFmt $0 "0x%08X" $0
    WriteRegDWORD HKCU "${UNINST_KEY}" "EstimatedSize" "$0"

    # Explorer caches icons by path, and an upgrade installs to the same path, so it would go on showing the icon of the
    # version before. SHCNE_ASSOCCHANGED makes it read them again; SHCNE_UPDATEITEM for the installed files does not.
    # The flag is SHCNF_FLUSH: return once the notification is delivered, as the installer may exit right after this.
    System::Call 'shell32::SHChangeNotify(i 0x08000000, i 0x1000, p 0, p 0)'
SectionEnd

Section "uninstall"
    !insertmacro wails.setShellContext
    !insertmacro albiagent.waitUntilClosed uninstall

    # If the user previously moved the install to another folder during an upgrade, this uninstaller belongs to an
    # orphaned copy: remove only its files and leave the active install's shortcuts, registry entry and WebView2 data.
    SetRegView 64
    ReadRegStr $0 HKCU "${UNINST_KEY}" "InstallLocation"
    StrCmp $0 "" un_active
    StrCmp $0 "$INSTDIR" un_active

    Delete "$INSTDIR\${PRODUCT_EXECUTABLE}"
    Delete "$INSTDIR\uninstall.exe"
    RMDir "$INSTDIR"
    Goto un_done

    un_active:
        # What WebView2 keeps for the window (theme, sidebar). The vault, providers.json and the sessions are in
        # $APPDATA\albiagent, shared with the command line, and stay.
        # WebView2 helper processes can take a moment to exit after the main executable closes, so retry briefly.
        StrCpy $1 0
        un_rm_webview:
            RMDir /r "$APPDATA\${PRODUCT_EXECUTABLE}"
            IfFileExists "$APPDATA\${PRODUCT_EXECUTABLE}\*.*" 0 un_rm_webview_done
            IntOp $1 $1 + 1
            IntCmp $1 4 un_rm_webview_done 0 un_rm_webview_done
            Sleep 500
            Goto un_rm_webview
        un_rm_webview_done:

        Delete "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk"
        Delete "$DESKTOP\${INFO_PRODUCTNAME}.lnk"

        !insertmacro wails.unassociateFiles
        !insertmacro wails.unassociateCustomProtocols

        # Not RMDir /r $INSTDIR, as in the Wails template: the folder is the user's choice and may hold other files.
        # Without /r it is only removed when empty.
        Delete "$INSTDIR\${PRODUCT_EXECUTABLE}"
        !insertmacro wails.deleteUninstaller
        RMDir "$INSTDIR"

    un_done:
SectionEnd
